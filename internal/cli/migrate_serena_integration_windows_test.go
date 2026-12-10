//go:build windows

package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/buildinfo"
	"mcp-local-hub/internal/daemon"
	"mcp-local-hub/internal/process"
)

const (
	migrateIntegrationFixtureEnv         = "MCPHUB_SERENA_INTEGRATION_FIXTURE"
	migrateIntegrationFixtureSHAEnv      = "MCPHUB_SERENA_INTEGRATION_FIXTURE_SHA256"
	migrateIntegrationEvidenceEnv        = "MCPHUB_SERENA_INTEGRATION_EVIDENCE"
	migrateIntegrationChildEnv           = "MCPHUB_SERENA_INTEGRATION_CHILD"
	migrateIntegrationProductEnv         = "MCPHUB_SERENA_INTEGRATION_COMMAND_PRODUCT"
	migrateIntegrationProductRequiredEnv = "MCPHUB_SERENA_INTEGRATION_COMMAND_PRODUCT_REQUIRED"
)

// This list selects inner fixture bodies only. The outer literal Go commands
// and their adapter never receive a selector or a replacement suite image.
var migrateIntegrationRoots = map[string]bool{
	"TestMigrateSerena_CatalogDynamicPool_RuntimeLegacyMissing_Proceeds":               true,
	"TestMigrateSerena_CallsInstallParsedManifest_NotDiskWrite":                        true,
	"TestMigrateSerena_DrivesSupervisorRestart":                                        true,
	"TestMigrateSerena_NilSpecRowsHealedBeforeSpawn":                                   true,
	"TestMigrateSerena_LiveSupervisor_ReapClearsTheGateBeforeWrite":                    true,
	"TestMigrateSerena_StartFailureAfterIntentCommit_DoesNotRollBackRegistry":          true,
	"TestMigrateSerena_PostCommitReconcileReadyTimeout_ExitsZeroWithWarning":           true,
	"TestMigrateSerena_PostCommitTimeoutSupervisorNotAlive_FailsLoud":                  true,
	"TestMigrateSerena_NoRunningSupervisor_SkipsReap_WritesAndStarts":                  true,
	"TestMigrateSerena_ConcurrentRegisterInWindow_AppearsInCommittedIntent":            true,
	"TestMigrateSerena_EmptyFirstSnapshot_WorkspaceRegisteredInWindow_RecomputesStart": true,
	"TestMigrateSerena_AlreadyMigrated_RegistryDrift_RefansOut":                        true,
	"TestMigrateSerena_EmptyFirstSnapshot_SupervisorRunning_LateReapClearsGate":        true,
	"TestMigrateSerena_Interlock_BlocksConcurrentSupervisorStartInWindow":              true,
	"TestWorkspaceRegisterSerena_NativePreparationProducerToTerminalFrame":             true,
}

type migrateIntegrationFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type migrateIntegrationFixture struct {
	Schema                string                 `json:"schema"`
	Mode                  string                 `json:"mode"`
	SourceEpoch           string                 `json:"source_epoch"`
	Version               string                 `json:"version"`
	Commit                string                 `json:"commit"`
	BuildDate             string                 `json:"build_date"`
	Image                 migrateIntegrationFile `json:"image"`
	CommandProductFixture migrateIntegrationFile `json:"command_product_fixture"`
}

const migrateIntegrationCleanupWindow = 10 * time.Second

// The attempt's work and namespace cleanup end before the child must return its
// result. The original enclosing Job still has its own terminal allowance.
type migrateIntegrationDeadlines struct {
	WorkDeadline    time.Time `json:"work_deadline"`
	CleanupDeadline time.Time `json:"cleanup_deadline"`
}

func migrateIntegrationDeadlinesFor(packageDeadline time.Time) migrateIntegrationDeadlines {
	cleanup := packageDeadline.Add(-2 * process.RetainedTerminationAllowance()).UTC()
	return migrateIntegrationDeadlines{WorkDeadline: cleanup.Add(-migrateIntegrationCleanupWindow), CleanupDeadline: cleanup}
}

func (d migrateIntegrationDeadlines) ownerDeadline() time.Time {
	return d.CleanupDeadline.Add(process.RetainedTerminationAllowance())
}

func (d migrateIntegrationDeadlines) validForAdmission(now time.Time) bool {
	window := d.CleanupDeadline.Sub(d.WorkDeadline)
	packageDeadline := d.ownerDeadline().Add(process.RetainedTerminationAllowance())
	return now.Before(d.WorkDeadline) && window > 0 && window <= migrateIntegrationCleanupWindow &&
		packageDeadline.Sub(now) <= 5*time.Minute
}

func (d migrateIntegrationDeadlines) testTimeoutAt(now time.Time) time.Duration {
	return d.ownerDeadline().Sub(now) - time.Millisecond
}

type migrateIntegrationRequest struct {
	Schema            string                 `json:"schema"`
	Nonce             string                 `json:"nonce"`
	Root              string                 `json:"root"`
	Fixture           migrateIntegrationFile `json:"fixture"`
	EvidenceDirectory string                 `json:"evidence_directory"`
	WorkingDirectory  string                 `json:"working_directory"`
	migrateIntegrationDeadlines
	TestTimeout string `json:"test_timeout"`
}

type migrateIntegrationScopeResult struct {
	ParentDirectory     string                                  `json:"parent_directory"`
	StateDirectory      string                                  `json:"state_directory"`
	Completed           bool                                    `json:"completed"`
	Failed              bool                                    `json:"failed"`
	Skipped             bool                                    `json:"skipped"`
	ProviderCalls       int                                     `json:"provider_calls"`
	APICreated          bool                                    `json:"api_created"`
	Namespace           api.IntegrationStateNamespaceSnapshotV1 `json:"namespace"`
	NamespaceCloseError string                                  `json:"namespace_close_error"`
}

type migrateIntegrationResult struct {
	Schema          string                                                  `json:"schema"`
	Qualification   string                                                  `json:"qualification"`
	Nonce           string                                                  `json:"nonce"`
	Root            string                                                  `json:"root"`
	Mode            string                                                  `json:"mode"`
	FixtureSHA256   string                                                  `json:"fixture_sha256"`
	RootEntries     int                                                     `json:"root_entries"`
	RootCompleted   bool                                                    `json:"root_completed"`
	RootFailed      bool                                                    `json:"root_failed"`
	RootSkipped     bool                                                    `json:"root_skipped"`
	PackageExitCode int                                                     `json:"package_exit_code"`
	Publisher       api.IntegrationPublisherImageSnapshotV1                 `json:"publisher"`
	CommandProduct  binaryadmission.WindowsCanonicalEntryBuildObservationV1 `json:"command_product"`
	Scopes          map[string]*migrateIntegrationScopeResult               `json:"scopes"`
}

type migrateIntegrationScope struct {
	namespace  *api.IntegrationStateNamespaceObservation
	closeProof *api.IntegrationStateNamespaceCloseObservation
	installer  *api.API
	result     *migrateIntegrationScopeResult
}

type migrateIntegrationChild struct {
	request          migrateIntegrationRequest
	fixture          migrateIntegrationFixture
	admissionContext context.Context
	namespaceContext context.Context
	workContext      context.Context
	cancel           context.CancelFunc
	publisher        *api.IntegrationPublisherImageObservation
	product          *binaryadmission.WindowsCanonicalEntrySetV1
	result           migrateIntegrationResult
	scopes           map[string]*migrateIntegrationScope
}

var migrateIntegrationCurrentChild *migrateIntegrationChild

type migrateIntegrationOwners struct {
	mu       sync.Mutex
	unknown  chan struct{}
	retained []*migrateIntegrationParentOriginal
}

var migrateIntegrationParents = migrateIntegrationOwners{unknown: make(chan struct{})}
var errMigrateIntegrationPriorUnknown = errors.New("prior integration original has unresolved native or IO ownership")

// Only the selected, allowlisted parent roots can enqueue a native invocation.
var migrateIntegrationSlots = sync.OnceValues(func() (chan struct{}, error) {
	parallel := flag.Lookup("test.parallel")
	if parallel == nil {
		return nil, errors.New("integration requires the Go test parallel limit")
	}
	limit, err := strconv.Atoi(parallel.Value.String())
	if err != nil || limit < 1 {
		return nil, errors.New("integration requires a positive Go test parallel limit")
	}
	return make(chan struct{}, min(limit, len(migrateIntegrationRoots))), nil
})

func (owners *migrateIntegrationOwners) hasUnknown() bool {
	select {
	case <-owners.unknown:
		return true
	default:
		return false
	}
}

type migrateIntegrationCapture struct {
	file            *os.File
	closeAttempted  bool
	uncertainHandle uintptr
	closeErr        error
}

func (c *migrateIntegrationCapture) close() error {
	if c.file != nil && !c.closeAttempted {
		// File.Close invalidates its Go descriptor even when native CloseHandle fails.
		original := c.file.Fd()
		c.closeAttempted = true
		c.closeErr = c.file.Close()
		if c.closeErr != nil {
			c.uncertainHandle = original
		}
	}
	return c.closeErr
}

type migrateIntegrationOriginalResult struct {
	status string
	err    error
}

type migrateIntegrationParentOriginal struct {
	owners         *migrateIntegrationOwners
	receipt        process.ContainedStreamReceiptV1
	stdout, stderr migrateIntegrationCapture
	retained       bool
}

func (o *migrateIntegrationParentOriginal) retain() {
	o.owners.mu.Lock()
	defer o.owners.mu.Unlock()
	if !o.retained {
		o.owners.retained = append(o.owners.retained, o)
		o.retained = true
		if len(o.owners.retained) == 1 {
			close(o.owners.unknown)
		}
	}
}

// Joining is repeatable. The worker settles its own original even if the
// named test is paused or unwinds before receiving the result.
func (o *migrateIntegrationParentOriginal) start(admission context.Context, slots chan struct{}, run func() migrateIntegrationOriginalResult) func() migrateIntegrationOriginalResult {
	done := make(chan struct{})
	var result migrateIntegrationOriginalResult
	go func() {
		defer close(done)
		select {
		case <-admission.Done():
			result.err = admission.Err()
			return
		case <-o.owners.unknown:
			result.err = errMigrateIntegrationPriorUnknown
			return
		case slots <- struct{}{}:
		}
		// A slot and cancellation or UNKNOWN can become ready together.
		err := admission.Err()
		if err == nil && o.owners.hasUnknown() {
			err = errMigrateIntegrationPriorUnknown
		}
		if end, ok := admission.Deadline(); err == nil && ok && !time.Now().Before(end) {
			err = context.DeadlineExceeded
		}
		if err != nil {
			<-slots
			result.err = err
			return
		}
		result = migrateIntegrationOriginalResult{status: "UNKNOWN", err: errors.New("integration original interrupted before completion")}
		defer func() {
			if cause := recover(); cause != nil {
				result.err = fmt.Errorf("integration original interrupted before completion: %v", cause)
			}
			if result.status == "UNKNOWN" {
				o.retain()
			} else {
				<-slots
			}
		}()
		result = run()
	}()
	return func() migrateIntegrationOriginalResult {
		<-done
		return result
	}
}

func (o *migrateIntegrationParentOriginal) runBeforeParallel(t *testing.T, bounds migrateIntegrationDeadlines, slots chan struct{}, run func(context.Context) migrateIntegrationOriginalResult) migrateIntegrationOriginalResult {
	t.Helper()
	owner, cancelOwner := context.WithDeadline(t.Context(), bounds.ownerDeadline())
	admission, cancelAdmission := context.WithDeadline(owner, bounds.WorkDeadline.Add(-time.Second))
	join := o.start(admission, slots, func() migrateIntegrationOriginalResult { return run(owner) })
	t.Cleanup(func() {
		cancelAdmission()
		cancelOwner()
		join()
	})
	t.Parallel()
	return join()
}

func (o *migrateIntegrationParentOriginal) openStderr(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return errors.Join(err, o.closeCaptures(false))
	}
	o.stderr.file = file
	return nil
}

func (o *migrateIntegrationParentOriginal) closeCaptures(syncFiles bool) error {
	var syncErr error
	if syncFiles {
		syncErr = errors.Join(o.stdout.file.Sync(), o.stderr.file.Sync())
	}
	closeErr := errors.Join(o.stdout.close(), o.stderr.close())
	if closeErr != nil {
		o.retain()
	}
	return errors.Join(syncErr, closeErr)
}

func migrateIntegrationDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func statMigrateIntegrationPin(pin migrateIntegrationFile, limit int64) (os.FileInfo, error) {
	if !filepath.IsAbs(pin.Path) || filepath.Clean(pin.Path) != pin.Path || pin.Bytes <= 0 || pin.Bytes > limit || !validLowerHexSHA256(pin.SHA256) {
		return nil, errors.New("invalid integration file pin")
	}
	before, err := os.Lstat(pin.Path)
	if err != nil || !before.Mode().IsRegular() || before.Size() != pin.Bytes {
		return nil, errors.Join(err, errors.New("integration file is not the pinned ordinary file"))
	}
	return before, nil
}

func readMigrateIntegrationFile(pin migrateIntegrationFile, limit int64) ([]byte, error) {
	before, err := statMigrateIntegrationPin(pin, limit)
	if err != nil {
		return nil, err
	}
	raw, err := readMigrateIntegrationBytes(pin.Path, before, os.Open)
	if err != nil {
		return nil, err
	}
	if migrateIntegrationDigest(raw) != pin.SHA256 {
		return nil, errors.New("integration file differs from its exact pin")
	}
	return raw, nil
}

func readMigrateIntegrationRequest(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return nil, errors.Join(err, errors.New("invalid integration request file"))
	}
	return readMigrateIntegrationBytes(path, info, os.Open)
}

// JSON callers have already bounded the original size. Image verification uses a streaming reader.
func readMigrateIntegrationBytes(path string, before os.FileInfo, open func(string) (*os.File, error)) ([]byte, error) {
	var raw []byte
	err := withMigrateIntegrationFile(path, before, open, func(file *os.File) error {
		var readErr error
		raw, readErr = io.ReadAll(io.LimitReader(file, before.Size()+1))
		if readErr == nil && int64(len(raw)) != before.Size() {
			return errors.New("integration file changed during read")
		}
		return readErr
	})
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func withMigrateIntegrationFile(path string, before os.FileInfo, open func(string) (*os.File, error), read func(*os.File) error) (err error) {
	if !os.SameFile(before, before) { // Resolve the Windows Lstat file ID before opening for data.
		return errors.New("integration file identity unavailable")
	}
	file, err := open(path)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	held, err := file.Stat()
	if err != nil {
		return err
	}
	if !held.Mode().IsRegular() || !os.SameFile(before, held) || held.Size() != before.Size() || !held.ModTime().Equal(before.ModTime()) {
		return errors.New("integration file changed before read")
	}
	if err := read(file); err != nil {
		return err
	}
	after, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !after.Mode().IsRegular() || !os.SameFile(held, after) || after.Size() != held.Size() || !after.ModTime().Equal(held.ModTime()) {
		return errors.New("integration file changed during read")
	}
	return nil
}

func openMigrateIntegrationImage(path string) (*os.File, error) {
	nativePath := path
	// Keep long absolute DOS and UNC fixture paths usable with CreateFileW.
	if len(path) >= 248 && !strings.HasPrefix(path, `\\?\`) && !strings.HasPrefix(path, `\\.\`) {
		if strings.HasPrefix(path, `\\`) {
			nativePath = `\\?\UNC\` + path[2:]
		} else {
			nativePath = `\\?\` + path
		}
	}
	name, err := windows.UTF16PtrFromString(nativePath)
	if err != nil {
		return nil, err
	}
	// Hold one read-only original across both hash and PE reads; writers and replacements cannot enter.
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func readMigrateIntegrationImage(pin migrateIntegrationFile) (binaryadmission.WindowsPublisherSourceIdentity, error) {
	var identity binaryadmission.WindowsPublisherSourceIdentity
	before, err := statMigrateIntegrationPin(pin, 64<<20)
	if err != nil {
		return identity, err
	}
	err = withMigrateIntegrationFile(pin.Path, before, openMigrateIntegrationImage, func(file *os.File) error {
		hash := sha256.New()
		n, err := io.Copy(hash, io.LimitReader(file, pin.Bytes+1))
		if err != nil {
			return err
		}
		if n != pin.Bytes || hex.EncodeToString(hash.Sum(nil)) != pin.SHA256 {
			return errors.New("integration image differs from its exact pin")
		}
		identity, err = binaryadmission.ParseWindowsIntegrationPublisherSourceIdentityAt(file, pin.Bytes)
		return err
	})
	if err != nil {
		return binaryadmission.WindowsPublisherSourceIdentity{}, err
	}
	return identity, nil
}

func decodeMigrateIntegration(raw []byte, value any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		return err
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("integration DATA must contain one JSON object")
	}
	return nil
}

func writeMigrateIntegrationJSON(path string, value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(append(raw, '\n'))
	return errors.Join(writeErr, f.Sync(), f.Close())
}

func readMigrateIntegrationFixture() (migrateIntegrationFixture, migrateIntegrationFile, error) {
	var fixture migrateIntegrationFixture
	path, digest := os.Getenv(migrateIntegrationFixtureEnv), os.Getenv(migrateIntegrationFixtureSHAEnv)
	info, err := os.Lstat(path)
	if err != nil {
		return fixture, migrateIntegrationFile{}, err
	}
	pin := migrateIntegrationFile{path, info.Size(), digest}
	raw, err := readMigrateIntegrationFile(pin, 64<<10)
	if err != nil {
		return fixture, pin, err
	}
	if err = decodeMigrateIntegration(raw, &fixture); err != nil {
		return fixture, pin, err
	}
	if fixture.Schema != "serena-integration-test-fixture-v1" || fixture.Mode != migrateIntegrationBuildMode || !validLowerHexSHA256(fixture.SourceEpoch) {
		return fixture, pin, errors.New("integration fixture schema, mode or source is invalid")
	}
	actual, err := readMigrateIntegrationImage(fixture.Image)
	if err != nil {
		return fixture, pin, err
	}
	if actual.SourceEpoch != fixture.SourceEpoch || actual.Version != fixture.Version || actual.Commit != fixture.Commit || actual.BuildDate != fixture.BuildDate {
		return fixture, pin, errors.New("integration image differs from its declared Source")
	}
	if _, err = readMigrateIntegrationFile(fixture.CommandProductFixture, 64<<10); err != nil {
		return fixture, pin, err
	}
	return fixture, pin, nil
}

func migrateIntegrationArgs(request migrateIntegrationRequest) []string {
	return []string{"-test.run=^" + regexp.QuoteMeta(request.Root) + "$", "-test.count=1", "-test.v=test2json", "-test.timeout=" + request.TestTimeout}
}

// The qualified command already holds its original directory and environment.
// Bind the relative Go watchdog only after this selected root has a slot.
func (request *migrateIntegrationRequest) bindCommand(cmd *exec.Cmd, requestPath string) error {
	now := time.Now()
	if request.WorkDeadline.Sub(now) <= time.Second {
		return errors.New("insufficient original budget for integration work and cleanup")
	}
	request.TestTimeout = request.testTimeoutAt(now).String()
	cmd.Args = append([]string{cmd.Path}, migrateIntegrationArgs(*request)...)
	lookup := func(key string) (string, bool) { return lookupEnvValueCaseFold(cmd.Env, key) }
	actor, _ := lookup(qualifiedUpgradeGUIActorEnv)
	if classifyCLITestHelperDispatch(cmd.Args, lookup, checkCLITestHelperPath) != (cliTestHelperDispatch{}) || actor != "" {
		return errors.New("integration child would inherit another test helper dispatch")
	}
	return writeMigrateIntegrationJSON(requestPath, *request)
}

func newMigrateIntegrationChild(request migrateIntegrationRequest) *migrateIntegrationChild {
	admission, cancelAdmission := context.WithDeadline(context.Background(), request.ownerDeadline())
	namespace, cancelNamespace := context.WithDeadline(admission, request.CleanupDeadline)
	work, cancelWork := context.WithDeadline(namespace, request.WorkDeadline)
	return &migrateIntegrationChild{
		request: request, admissionContext: admission, namespaceContext: namespace, workContext: work,
		cancel: func() {
			cancelWork()
			cancelNamespace()
			cancelAdmission()
		},
	}
}

// This runs before helper fast paths, but it does not run m.Run. An admitted
// child continues through the same normal package bootstrap and cleanup below.
func beginMigrateSerenaIntegrationChild(dispatch cliTestHelperDispatch) error {
	path, present := os.LookupEnv(migrateIntegrationChildEnv)
	_, sourceErr := buildinfo.CurrentIntegrationPublisherSource()
	if !present {
		if sourceErr == nil || !errors.Is(sourceErr, buildinfo.ErrPublisherSourcePurpose) {
			return errors.New("integration image requires its exact inner invocation")
		}
		return nil
	}
	if sourceErr != nil || dispatch != (cliTestHelperDispatch{}) || os.Getenv(qualifiedUpgradeGUIActorEnv) != "" || !filepath.IsAbs(path) || filepath.Base(path) != "request.json" {
		return errors.Join(sourceErr, errors.New("integration child conflicts with helper dispatch or purpose"))
	}
	raw, err := readMigrateIntegrationRequest(path)
	if err != nil {
		return err
	}
	var request migrateIntegrationRequest
	if err = decodeMigrateIntegration(raw, &request); err != nil {
		return err
	}
	testTimeout, timeoutErr := time.ParseDuration(request.TestTimeout)
	if request.Schema != "serena-integration-test-invocation-v1" || !validLowerHexSHA256(request.Nonce) || !migrateIntegrationRoots[request.Root] || request.EvidenceDirectory != filepath.Dir(path) || !request.validForAdmission(time.Now()) || timeoutErr != nil || testTimeout <= 0 || testTimeout > 5*time.Minute {
		return errors.New("integration invocation identity or original deadline is invalid")
	}
	wantArgs := migrateIntegrationArgs(request)
	if len(os.Args) != len(wantArgs)+1 {
		return errors.New("integration invocation argv differs")
	}
	for i, want := range wantArgs {
		if os.Args[i+1] != want {
			return errors.New("integration invocation argv differs")
		}
	}
	workingDirectory, err := os.Getwd()
	if err != nil || !filepath.IsAbs(request.WorkingDirectory) || workingDirectory != request.WorkingDirectory {
		return errors.Join(err, errors.New("integration child changed the original test working directory"))
	}
	if _, err = os.Lstat(filepath.Join(request.EvidenceDirectory, "result.json")); !errors.Is(err, os.ErrNotExist) {
		return errors.New("integration result destination is not fresh")
	}
	fixture, pin, err := readMigrateIntegrationFixture()
	if err != nil || pin != request.Fixture {
		return errors.Join(err, errors.New("integration request fixture differs"))
	}
	if os.Getenv(migrateIntegrationProductEnv) != fixture.CommandProductFixture.Path || os.Getenv(migrateIntegrationProductRequiredEnv) != "1" {
		return errors.New("integration command Product input differs")
	}
	child := newMigrateIntegrationChild(request)
	native, err := process.ObserveCurrentPublisherNative(child.admissionContext)
	if err != nil {
		child.cancel()
		return err
	}
	publisher, err := api.NewCurrentIntegrationPublisherImageObservation(child.admissionContext, native)
	if err != nil {
		child.cancel()
		return err
	}
	view := publisher.Snapshot()
	if view.Image.ImageSHA256 != fixture.Image.SHA256 || publisher.SourceEpoch() != fixture.SourceEpoch || view.Image.Version != fixture.Version || view.Image.Commit != fixture.Commit || view.Image.BuildDate != fixture.BuildDate {
		child.cancel()
		return errors.New("actual current integration publisher differs from the fixture")
	}
	self, err := os.Stat(native.NativeImagePathForQualification())
	issued, issuedErr := os.Stat(fixture.Image.Path)
	if err != nil || issuedErr != nil || !os.SameFile(self, issued) {
		child.cancel()
		return errors.Join(err, issuedErr, errors.New("integration fixture is not actual native self"))
	}
	child.fixture, child.publisher = fixture, publisher
	child.scopes = make(map[string]*migrateIntegrationScope)
	child.result = migrateIntegrationResult{Schema: "serena-integration-test-result-v1", Nonce: request.Nonce, Root: request.Root, Mode: fixture.Mode, FixtureSHA256: pin.SHA256, Publisher: view, Scopes: make(map[string]*migrateIntegrationScopeResult)}
	migrateIntegrationCurrentChild = child
	return nil
}

func prepareMigrateSerenaIntegrationRun() error {
	child := migrateIntegrationCurrentChild
	if child == nil {
		return nil
	}
	if err := child.publisher.Validate(child.workContext); err != nil {
		return err
	}
	if !flag.Parsed() {
		flag.Parse()
	}
	remaining := child.request.testTimeoutAt(time.Now())
	if remaining <= 0 {
		return context.DeadlineExceeded
	}
	// This secondary testing alarm is shortened after ordinary bootstrap. The
	// original contained owner and all operation contexts keep absolute bounds.
	return flag.Set("test.timeout", remaining.String())
}

func finishMigrateSerenaIntegrationChild(code int) error {
	child := migrateIntegrationCurrentChild
	if child == nil {
		return nil
	}
	defer child.cancel()
	child.result.PackageExitCode = code
	child.result.Qualification = "PASS"
	// The original publisher remains available for final receiving after the
	// namespace cleanup horizon. This check starts no preparation work.
	if err := child.publisher.Validate(child.admissionContext); err != nil {
		child.result.PackageExitCode = 1
	}
	if err := validateMigrateIntegrationResult(child.request, child.fixture, child.result); err != nil {
		child.result.PackageExitCode = 1
		child.result.Qualification = "FAIL"
		return errors.Join(err, writeMigrateIntegrationJSON(filepath.Join(child.request.EvidenceDirectory, "result.json"), child.result))
	}
	return writeMigrateIntegrationJSON(filepath.Join(child.request.EvidenceDirectory, "result.json"), child.result)
}

// The existing contained runner returns immutable original settlement. There
// is no public late-receive operation. Keep these exact capabilities alive on
// UNKNOWN; do not run more tests, restore inputs, clean roots, or call os.Exit.
// The existing original outer owner retains its unchanged work/cleanup bounds.
// Its later action is never reclassified here as an inner close proof.
func retainSerenaIntegrationUnknown() {
	unknown := migrateIntegrationParents.hasUnknown()
	child := migrateIntegrationCurrentChild
	if child != nil {
		for _, scope := range child.scopes {
			if scope.namespace != nil && scope.closeProof == nil {
				unknown = true
			}
		}
	}
	if !unknown {
		return
	}
	if child != nil {
		child.result.PackageExitCode = 1
		child.result.Qualification = "UNKNOWN"
		if err := writeMigrateIntegrationJSON(filepath.Join(child.request.EvidenceDirectory, "result.json"), child.result); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "integration UNKNOWN receiving:", err)
		}
	}
	_, _ = fmt.Fprintln(os.Stderr, "integration qualification FAIL/UNKNOWN; original owners retained without late receiving, cleanup, new work or deadline extension")
	for {
		time.Sleep(time.Second)
	}
}

// Return true only in the ordinary parent after its actual child has passed.
// In the admitted child the unchanged body below this call executes once.
func runSerenaIntegrationChild(t *testing.T) bool {
	t.Helper()
	if !migrateIntegrationRoots[t.Name()] {
		t.Fatal("unrecognized integration root")
	}
	child := migrateIntegrationCurrentChild
	if child == nil {
		runMigrateSerenaIntegrationParent(t)
		return true
	}
	if t.Name() != child.request.Root || child.result.RootEntries != 0 {
		t.Fatal("integration root entry differs or repeated")
	}
	child.result.RootEntries++
	t.Cleanup(func() {
		child.result.RootCompleted = true
		child.result.RootFailed = t.Failed()
		child.result.RootSkipped = t.Skipped()
	})
	product := loadWindowsCanonicalEntryFixture(t, migrateIntegrationProductEnv, migrateIntegrationProductRequiredEnv)
	if product.Observation.SourceEpoch != child.publisher.SourceEpoch() || product.Observation.EntrySet.ProductArtifact.Version != child.fixture.Version || product.Observation.EntrySet.ProductArtifact.Commit != child.fixture.Commit || product.Observation.EntrySet.ProductArtifact.BuildDate != child.fixture.BuildDate {
		t.Fatal("ordinary command Product Source differs from integration Source")
	}
	if _, err := readMigrateIntegrationFile(child.fixture.CommandProductFixture, 64<<10); err != nil {
		t.Fatal(err)
	}
	child.product, child.result.CommandProduct = product.Original, product.Observation
	return false
}

func serenaIntegrationStateDir(t *testing.T) string {
	t.Helper()
	child := migrateIntegrationCurrentChild
	if child == nil {
		return apitest.HardenedTempDir(t)
	}
	if err := child.workContext.Err(); err != nil {
		t.Fatal(err)
	}
	parent, err := os.MkdirTemp("", "sp-")
	if err != nil {
		t.Fatal(err)
	}
	if err := apitest.HardenedDirForTestMain(parent); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() || t.Skipped() || !serenaIntegrationNamespaceClosedForTest(t) {
			t.Logf("private integration parent retained after failed/skipped work or without original namespace close: %s", parent)
			return
		}
		if err := apitest.RemoveTestMainRoot(parent); err != nil {
			t.Error(err)
		}
	})
	return serenaIntegrationStateDirWithParent(t, parent)
}

func serenaIntegrationStateDirWithParent(t *testing.T, parent string) string {
	t.Helper()
	child := migrateIntegrationCurrentChild
	if child == nil {
		t.Fatal("private integration parent requires the admitted child")
	}
	if child.result.RootEntries != 1 || child.product == nil || child.scopes[t.Name()] != nil {
		t.Fatal("integration state requires its original selected root")
	}
	result := &migrateIntegrationScopeResult{ParentDirectory: parent}
	scope := &migrateIntegrationScope{result: result}
	child.scopes[t.Name()] = scope
	child.result.Scopes[t.Name()] = result
	t.Cleanup(func() { result.Completed = true; result.Failed = t.Failed(); result.Skipped = t.Skipped() })
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	id := hex.EncodeToString(nonce[:])
	// Every caller owns a fresh parent. Keep the leaf short for Windows native module loads.
	if err := child.workContext.Err(); err != nil {
		t.Fatal(err)
	}
	namespace, err := api.AcquireIntegrationStateNamespaceObserved(child.namespaceContext, child.publisher, api.IntegrationStateNamespaceRequest{ParentDirectory: parent, LeafName: "s", OperationID: id})
	scope.namespace = namespace
	if namespace != nil {
		t.Cleanup(func() {
			proof, closeErr := namespace.CloseObserved()
			if closeErr == nil {
				closeErr = proof.Validate(namespace)
			}
			if closeErr == nil {
				scope.closeProof = proof
			}
			result.Namespace = namespace.Snapshot()
			if closeErr != nil {
				result.NamespaceCloseError = closeErr.Error()
				t.Error(closeErr)
			}
		})
	}
	if err != nil || namespace == nil {
		t.Fatalf("private integration namespace: %v", err)
	}
	root, err := namespace.StateDir(child.workContext)
	if err != nil {
		t.Fatal(err)
	}
	result.StateDirectory = root
	return root
}

func serenaIntegrationNamespaceClosedForTest(t *testing.T) bool {
	scope := serenaIntegrationScopeForTest(t)
	return scope != nil && scope.namespace != nil && scope.closeProof != nil && scope.closeProof.Validate(scope.namespace) == nil
}

func runMigrateSerenaIntegrationFixture(t *testing.T, ctx context.Context, w io.Writer) error {
	return runMigrateSerenaIntegrationFixtureWithDeps(t, ctx, w, defaultMigrateSerenaRunDeps(), true)
}

func runMigrateSerenaIntegrationFixtureWithDeps(t *testing.T, ctx context.Context, w io.Writer, deps migrateSerenaRunDeps, realProvider bool) error {
	t.Helper()
	child := migrateIntegrationCurrentChild
	if child == nil {
		return runMigrateSerenaDynamicPoolWithDeps(ctx, w, deps)
	}
	scope := serenaIntegrationScopeForTest(t)
	if scope == nil {
		return errors.New("integration operation has no original test namespace")
	}
	bounded, cancel := context.WithDeadline(ctx, child.request.WorkDeadline)
	defer cancel()
	installer, err := serenaIntegrationAPIForTest(t, bounded)
	if err != nil {
		return err
	}
	if realProvider {
		scope.result.ProviderCalls++
	}
	deps.newInstallAPI = func() *api.API { return installer }
	// newInstallOperation is deliberately retained, including the one existing
	// caller-only reap-refusal subtest. No real preparation is replaced by a stub.
	err = runMigrateSerenaDynamicPoolWithDeps(bounded, w, deps)
	var early *daemon.HTTPHostPreparedEarlyExitError
	if errors.As(err, &early) {
		_, stdout, stderr, complete := early.OriginalDiagnostic()
		if complete {
			t.Logf("private prepared host stdout (%d bytes, truncated=%t): %q", stdout.Bytes, stdout.Truncated(), stdout.Prefix)
			t.Logf("private prepared host stderr (%d bytes, truncated=%t): %q", stderr.Bytes, stderr.Truncated(), stderr.Prefix)
		}
	}
	return err
}

func serenaIntegrationScopeForTest(t *testing.T) *migrateIntegrationScope {
	child := migrateIntegrationCurrentChild
	if child == nil {
		return nil
	}
	var scope *migrateIntegrationScope
	longest := 0
	for name, candidate := range child.scopes {
		if (t.Name() == name || strings.HasPrefix(t.Name(), name+"/")) && len(name) > longest {
			scope = candidate
			longest = len(name)
		}
	}
	return scope
}

func serenaIntegrationFixtureActive() bool { return migrateIntegrationCurrentChild != nil }

func serenaIntegrationAPIForTest(t *testing.T, ctx context.Context) (*api.API, error) {
	t.Helper()
	child, scope := migrateIntegrationCurrentChild, serenaIntegrationScopeForTest(t)
	if child == nil || scope == nil {
		return nil, errors.New("integration API requires its admitted child and private namespace")
	}
	bounded, cancel, err := serenaIntegrationWorkContext(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	if err := scope.namespace.Validate(bounded); err != nil {
		return nil, err
	}
	if scope.installer == nil {
		scope.installer, err = api.NewAPIWithIntegrationSerenaPreparation(bounded, scope.namespace, child.product, newIntegrationSerenaPreparationAssembly(scope.namespace))
		if err != nil {
			return nil, err
		}
		scope.result.APICreated = true
	}
	return scope.installer, nil
}

func serenaIntegrationWorkContext(ctx context.Context) (context.Context, context.CancelFunc, error) {
	child := migrateIntegrationCurrentChild
	if child == nil || ctx == nil {
		return nil, nil, errors.New("integration work requires its original child context")
	}
	if err := child.workContext.Err(); err != nil {
		return nil, nil, err
	}
	bounded, cancel := context.WithDeadline(ctx, child.request.WorkDeadline)
	return bounded, cancel, nil
}

func serenaIntegrationCommandProductForTest(t *testing.T) (*binaryadmission.WindowsCanonicalEntrySetV1, error) {
	t.Helper()
	child := migrateIntegrationCurrentChild
	if child == nil || child.product == nil {
		return nil, errors.New("integration command Product owner is unavailable")
	}
	if err := child.product.VerifyUnchanged(); err != nil {
		return nil, err
	}
	return child.product, nil
}

func migrateIntegrationScopeNames(root string) []string {
	if root == "TestMigrateSerena_PostCommitTimeoutSupervisorNotAlive_FailsLoud" {
		return []string{root + "/dead_supervisor", root + "/undeterminable_probe"}
	}
	return []string{root}
}

func validateMigrateIntegrationResult(request migrateIntegrationRequest, fixture migrateIntegrationFixture, result migrateIntegrationResult) error {
	if result.Schema != "serena-integration-test-result-v1" || result.Qualification != "PASS" || result.Nonce != request.Nonce || result.Root != request.Root || result.Mode != fixture.Mode || result.FixtureSHA256 != request.Fixture.SHA256 || result.RootEntries != 1 || !result.RootCompleted || result.RootFailed || result.RootSkipped || result.PackageExitCode != 0 {
		return errors.New("integration child did not complete its actual unskipped root")
	}
	image := result.Publisher.Image
	if result.Publisher.Purpose != buildinfo.PublisherPurposeIntegration || image.ImageSHA256 != fixture.Image.SHA256 || image.SourceEpoch != fixture.SourceEpoch || image.Commit != fixture.Commit || image.Version != fixture.Version || image.BuildDate != fixture.BuildDate || !image.ResourcesClosed || result.CommandProduct.SourceEpoch != fixture.SourceEpoch {
		return errors.New("integration child publisher or ordinary Product proof differs")
	}
	expected := migrateIntegrationScopeNames(request.Root)
	if len(result.Scopes) != len(expected) {
		return errors.New("integration child namespace leaf membership differs")
	}
	for _, name := range expected {
		v := result.Scopes[name]
		providerCalls := 1
		if request.Root == "TestWorkspaceRegisterSerena_NativePreparationProducerToTerminalFrame" {
			providerCalls = 0
		}
		if v == nil || !v.Completed || v.Failed || v.Skipped || !v.APICreated || v.ProviderCalls != providerCalls || v.NamespaceCloseError != "" || !v.Namespace.Acquired || !v.Namespace.OwnHandlesClosed || v.Namespace.Origin != "private-integration" || v.Namespace.SourceEpoch != fixture.SourceEpoch || v.Namespace.SourceCommit != fixture.Commit || v.Namespace.PrincipalSIDSHA256 != result.Publisher.Native.PrincipalSIDSHA256 {
			return fmt.Errorf("integration namespace leaf did not complete: %s", name)
		}
	}
	return nil
}

func migrateIntegrationTranscript(raw []byte, root string) error {
	want := []string{root}
	if root == "TestMigrateSerena_DrivesSupervisorRestart" {
		want = append(want, root+"/reap_fires_BEFORE_the_intent_write;_start_fires_AFTER", root+"/fail-loud_when_the_prior_supervisor_cannot_be_reaped_—_intent_NOT_written")
	} else if root == "TestMigrateSerena_PostCommitTimeoutSupervisorNotAlive_FailsLoud" {
		want = append(want, migrateIntegrationScopeNames(root)...)
	}
	runs, passes := make(map[string]int), make(map[string]int)
	s := bufio.NewScanner(bytes.NewReader(raw))
	s.Buffer(make([]byte, 4096), 1<<20)
	for s.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s.Text()), "\x16"))
		if strings.HasPrefix(line, "=== RUN   ") {
			runs[strings.TrimPrefix(line, "=== RUN   ")]++
		}
		if strings.HasPrefix(line, "--- FAIL:") || strings.HasPrefix(line, "--- SKIP:") {
			return errors.New("integration transcript contains a failed or skipped test")
		}
		if strings.HasPrefix(line, "--- PASS: ") {
			name, _, found := strings.Cut(strings.TrimPrefix(line, "--- PASS: "), " (")
			if !found {
				return errors.New("malformed integration test terminal")
			}
			passes[name]++
		}
	}
	if err := s.Err(); err != nil {
		return err
	}
	if len(runs) != len(want) || len(passes) != len(want) {
		return errors.New("integration transcript root/leaf set differs")
	}
	for _, name := range want {
		if runs[name] != 1 || passes[name] != 1 {
			return fmt.Errorf("missing unique integration test entry/terminal: %s", name)
		}
	}
	return nil
}

func integrationEnvironment(base []string, values map[string]string) []string {
	result := make([]string, 0, len(base)+len(values))
	for _, item := range base {
		key, _, ok := strings.Cut(item, "=")
		replaced := false
		for name := range values {
			if strings.EqualFold(key, name) {
				replaced = true
				break
			}
		}
		if ok && !replaced {
			result = append(result, item)
		}
	}
	for key, value := range values {
		result = append(result, key+"="+value)
	}
	return result
}

func migrateIntegrationOriginalSucceeded(receipt process.ContainedStreamReceiptV1) bool {
	native := receipt.NativeSettlement.Snapshot()
	return receipt.NativeSettlement.Complete() && receipt.IOSettlement.Complete() && receipt.StartAttempted &&
		receipt.RootIdentity.Known && receipt.RootWaitKnown && receipt.RootExitCode == 0 && receipt.RootExitError == nil &&
		native.RootIdentity.Known && native.RootIdentity.NativeBirthFILETIME != 0 && native.RootWaitKnown &&
		native.RootExitCode == 0 && !native.NoChildKnown && receipt.PrimaryError == nil && receipt.CleanupError == nil
}

func runMigrateSerenaIntegrationParent(t *testing.T) {
	t.Helper()
	if migrateIntegrationParents.hasUnknown() {
		t.Fatal(errMigrateIntegrationPriorUnknown)
	}
	slots, err := migrateIntegrationSlots()
	if err != nil {
		t.Fatal(err)
	}
	deadline, finite := t.Deadline()
	if !finite {
		t.Fatal("integration child requires the original finite test deadline")
	}
	bounds := migrateIntegrationDeadlinesFor(deadline)
	if time.Until(bounds.WorkDeadline) <= time.Second {
		t.Fatal("insufficient original budget for integration work and cleanup")
	}
	fixture, fixturePin, err := readMigrateIntegrationFixture()
	if err != nil {
		t.Fatal(err)
	}
	source, err := buildinfo.CurrentPublisherSource()
	version, commit, date := buildinfo.Get()
	if err != nil || source.Validate(fixture.SourceEpoch) != nil || version != fixture.Version || commit != fixture.Commit || date != fixture.BuildDate {
		t.Fatalf("integration fixture differs from ordinary parent Source: %v", err)
	}
	evidenceRoot := os.Getenv(migrateIntegrationEvidenceEnv)
	rootInfo, err := os.Lstat(evidenceRoot)
	if err != nil || !filepath.IsAbs(evidenceRoot) || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("integration evidence requires its supplied ordinary directory: %v", err)
	}
	directory, err := os.MkdirTemp(evidenceRoot, "mi-")
	if err != nil {
		t.Fatal(err)
	}
	if err = apitest.HardenedDirForTestMain(directory); err != nil {
		t.Fatal(err)
	}
	var nonce [32]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	workingDirectory, err := os.Getwd()
	if err != nil || !filepath.IsAbs(workingDirectory) {
		t.Fatalf("integration parent working directory: %v", err)
	}
	request := migrateIntegrationRequest{Schema: "serena-integration-test-invocation-v1", Nonce: hex.EncodeToString(nonce[:]), Root: t.Name(), Fixture: fixturePin, EvidenceDirectory: directory, WorkingDirectory: workingDirectory, migrateIntegrationDeadlines: bounds}
	requestPath := filepath.Join(directory, "request.json")
	cmd := exec.Command(fixture.Image.Path)
	cmd.Env = integrationEnvironment(os.Environ(), map[string]string{migrateIntegrationChildEnv: requestPath, migrateIntegrationProductEnv: fixture.CommandProductFixture.Path, migrateIntegrationProductRequiredEnv: "1"})
	cmd.Dir = workingDirectory
	cmd.Env = cmd.Environ()
	original := &migrateIntegrationParentOriginal{owners: &migrateIntegrationParents}
	outcome := original.runBeforeParallel(t, bounds, slots, func(ctx context.Context) migrateIntegrationOriginalResult {
		if err := request.bindCommand(cmd, requestPath); err != nil {
			return migrateIntegrationOriginalResult{err: err}
		}
		stdout, err := os.OpenFile(filepath.Join(directory, "stdout.txt"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return migrateIntegrationOriginalResult{err: err}
		}
		original.stdout.file = stdout
		if err := original.openStderr(filepath.Join(directory, "stderr.txt")); err != nil {
			if original.retained {
				return migrateIntegrationOriginalResult{status: "UNKNOWN", err: err}
			}
			return migrateIntegrationOriginalResult{err: err}
		}
		options := process.ContainedStreamOptions{
			CleanupTimeout:          process.RetainedTerminationAllowance(),
			AbsoluteCleanupDeadline: deadline,
			StdoutByteLimit:         64 << 20,
			StderrByteLimit:         16 << 20,
			Stderr:                  original.stderr.file,
		}
		receipt, runErr := process.RunContainedStreamObserved(ctx, cmd, options, func(reader io.Reader) error {
			_, err := io.Copy(stdout, reader)
			return err
		})
		return original.receiveCompletion(request, fixture, receipt, runErr)
	})
	if outcome.status == "UNKNOWN" {
		t.Errorf("integration child original UNKNOWN; evidence %s: %v", directory, outcome.err)
		retainSerenaIntegrationUnknown()
	}
	if outcome.err != nil {
		t.Fatalf("integration child evidence %s: %v", directory, outcome.err)
	}
	t.Logf("integration child original settled; evidence=%s", directory)
}

func (original *migrateIntegrationParentOriginal) receiveCompletion(request migrateIntegrationRequest, fixture migrateIntegrationFixture, receipt process.ContainedStreamReceiptV1, runErr error) migrateIntegrationOriginalResult {
	directory := request.EvidenceDirectory
	original.receipt = receipt
	nativeComplete, ioComplete := receipt.NativeSettlement.Complete(), receipt.IOSettlement.Complete()
	native := receipt.NativeSettlement.Snapshot()
	if !nativeComplete || !ioComplete {
		original.retain()
	}
	var outputErr error
	if ioComplete {
		outputErr = original.closeCaptures(true)
	}
	var result migrateIntegrationResult
	var resultErr error
	var stdoutBytes, stderrBytes []byte
	if ioComplete && outputErr == nil {
		stdoutBytes, outputErr = os.ReadFile(filepath.Join(directory, "stdout.txt"))
		var stderrErr error
		stderrBytes, stderrErr = os.ReadFile(filepath.Join(directory, "stderr.txt"))
		outputErr = errors.Join(outputErr, stderrErr)
		if int64(len(stdoutBytes)) != receipt.IOSettlement.Stdout.Bytes || int64(len(stderrBytes)) != receipt.IOSettlement.Stderr.Bytes {
			outputErr = errors.Join(outputErr, errors.New("settled integration capture size differs from original IO accounting"))
		}
	}
	if nativeComplete && ioComplete && outputErr == nil {
		resultRaw, err := os.ReadFile(filepath.Join(directory, "result.json"))
		resultErr = err
		if err == nil {
			resultErr = decodeMigrateIntegration(resultRaw, &result)
		}
		if resultErr == nil {
			resultErr = validateMigrateIntegrationResult(request, fixture, result)
		}
		if resultErr == nil {
			resultErr = migrateIntegrationTranscript(stdoutBytes, request.Root)
		}
		if resultErr == nil && (result.Publisher.Native.PID != uint32(native.RootIdentity.PID) || result.Publisher.Native.NativeBirthFILETIME != native.RootIdentity.NativeBirthFILETIME) {
			resultErr = errors.New("child native publisher differs from the original contained process")
		}
	}
	settledSuccess := migrateIntegrationOriginalSucceeded(receipt)
	if !settledSuccess {
		resultErr = errors.Join(resultErr, errors.New("integration original native/IO settlement or actual child success is unavailable"))
	}
	joinedErr := errors.Join(runErr, receipt.PrimaryError, receipt.CleanupError, outputErr, resultErr)
	report := struct {
		Schema         string                          `json:"schema"`
		Request        migrateIntegrationRequest       `json:"request"`
		Native         process.ContainedNativeSnapshot `json:"native"`
		IO             process.ContainedIOSettlement   `json:"io"`
		NativeComplete bool                            `json:"native_complete"`
		IOComplete     bool                            `json:"io_complete"`
		Status         string                          `json:"status"`
		Error          string                          `json:"error"`
		Stdout         *migrateIntegrationFile         `json:"stdout"`
		Stderr         *migrateIntegrationFile         `json:"stderr"`
		Result         migrateIntegrationResult        `json:"result"`
	}{Schema: "serena-integration-test-owner-receipt-v1", Request: request, Native: native, IO: receipt.IOSettlement, NativeComplete: nativeComplete, IOComplete: ioComplete, Status: "PASS", Result: result}
	if ioComplete && outputErr == nil {
		report.Stdout = &migrateIntegrationFile{filepath.Join(directory, "stdout.txt"), int64(len(stdoutBytes)), migrateIntegrationDigest(stdoutBytes)}
		report.Stderr = &migrateIntegrationFile{filepath.Join(directory, "stderr.txt"), int64(len(stderrBytes)), migrateIntegrationDigest(stderrBytes)}
	}
	if joinedErr != nil {
		report.Status = "FAIL"
		report.Error = joinedErr.Error()
	}
	if result.Qualification == "UNKNOWN" {
		original.retain()
	}
	if original.retained {
		report.Status = "UNKNOWN"
	}
	writeErr := writeMigrateIntegrationJSON(filepath.Join(directory, "owner-receipt.json"), report)
	return migrateIntegrationOriginalResult{status: report.Status, err: errors.Join(joinedErr, writeErr)}
}
