//go:build windows

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/buildinfo"
	"mcp-local-hub/internal/process"
)

func TestSerenaIntegrationOriginalDeadlines(t *testing.T) {
	now := time.Now()
	end := now.Add(5 * time.Minute)
	bounds := migrateIntegrationDeadlinesFor(end)
	if !bounds.validForAdmission(now) {
		t.Fatal("the original five-minute package bound was rejected")
	}
	request := migrateIntegrationRequest{Schema: "serena-integration-test-invocation-v1", migrateIntegrationDeadlines: bounds}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	keys := []string{"schema", "nonce", "root", "fixture", "evidence_directory", "working_directory", "work_deadline", "cleanup_deadline", "test_timeout"}
	if len(fields) != len(keys) {
		t.Fatalf("request has %d top-level fields, want %d", len(fields), len(keys))
	}
	for _, key := range keys {
		if fields[key] == nil {
			t.Fatalf("request lacks top-level field %q", key)
		}
	}
	var decoded migrateIntegrationRequest
	if err := decodeMigrateIntegration(raw, &decoded); err != nil || decoded != request {
		t.Fatalf("request round trip = %+v, error = %v", decoded, err)
	}
	child := newMigrateIntegrationChild(decoded)
	t.Cleanup(child.cancel)
	for _, test := range []struct {
		name string
		ctx  context.Context
		want time.Time
	}{
		{"work", child.workContext, end.Add(-20 * time.Second)},
		{"namespace cleanup", child.namespaceContext, end.Add(-10 * time.Second)},
		{"publisher and enclosing child", child.admissionContext, end.Add(-5 * time.Second)},
	} {
		got, ok := test.ctx.Deadline()
		if !ok || !got.Equal(test.want) {
			t.Errorf("%s deadline = %v, want %v", test.name, got, test.want)
		}
	}
	if got := bounds.testTimeoutAt(bounds.WorkDeadline); got != 15*time.Second-time.Millisecond {
		t.Errorf("child testing alarm at work deadline = %s", got)
	}
	if got := bounds.testTimeoutAt(bounds.CleanupDeadline); got != 5*time.Second-time.Millisecond {
		t.Errorf("child testing alarm at namespace cleanup deadline = %s", got)
	}
	if got := bounds.testTimeoutAt(bounds.ownerDeadline()); got >= 0 {
		t.Errorf("expired child testing alarm was renewed: %s", got)
	}
	if got := end.Sub(bounds.ownerDeadline()); got != process.RetainedTerminationAllowance() {
		t.Errorf("enclosing original Job settlement allowance = %s", got)
	}
	// Exercise the original context chain after work expires, inside its
	// cleanup window. The isolated clock never waits for wall time.
	synctest.Test(t, func(t *testing.T) {
		d := migrateIntegrationDeadlinesFor(time.Now().Add(20*time.Second - time.Nanosecond))
		settling := newMigrateIntegrationChild(migrateIntegrationRequest{migrateIntegrationDeadlines: d})
		t.Cleanup(settling.cancel)
		if !errors.Is(settling.workContext.Err(), context.DeadlineExceeded) || settling.namespaceContext.Err() != nil || settling.admissionContext.Err() != nil {
			t.Fatal("expiry of work canceled the original namespace or publisher observation")
		}
		settling.cancel()
		if !errors.Is(settling.workContext.Err(), context.DeadlineExceeded) || !errors.Is(settling.namespaceContext.Err(), context.Canceled) || !errors.Is(settling.admissionContext.Err(), context.Canceled) {
			t.Fatal("finishing the original child lost the work cause or left a receiving context open")
		}
	})
	for _, test := range []struct {
		name   string
		now    time.Time
		bounds migrateIntegrationDeadlines
	}{
		{"work expired", bounds.WorkDeadline, bounds},
		{"empty cleanup", now, migrateIntegrationDeadlines{WorkDeadline: bounds.WorkDeadline, CleanupDeadline: bounds.WorkDeadline}},
		{"cleanup renewed", now, migrateIntegrationDeadlines{WorkDeadline: bounds.WorkDeadline, CleanupDeadline: bounds.CleanupDeadline.Add(time.Nanosecond)}},
		{"package renewed", now, migrateIntegrationDeadlinesFor(end.Add(time.Nanosecond))},
	} {
		if test.bounds.validForAdmission(test.now) {
			t.Errorf("%s admitted", test.name)
		}
	}
}

func TestSerenaIntegrationTranscriptRequiresActualUnskippedRoot(t *testing.T) {
	const root = "TestMigrateSerena_CatalogDynamicPool_RuntimeLegacyMissing_Proceeds"
	good := "\x16=== RUN   " + root + "\n\x16--- PASS: " + root + " (0.01s)\n\x16PASS\n"
	if err := migrateIntegrationTranscript([]byte(good), root); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"no tests":           "testing: warning: no tests to run\nPASS\n",
		"missing entry":      "--- PASS: " + root + " (0.01s)\nPASS\n",
		"skipped":            strings.Replace(good, "--- PASS:", "--- SKIP:", 1),
		"failed":             strings.Replace(good, "--- PASS:", "--- FAIL:", 1),
		"duplicate terminal": good + "--- PASS: " + root + " (0.01s)\n",
		"another root":       strings.ReplaceAll(good, root, "TestUnrelated"),
	} {
		t.Run(name, func(t *testing.T) {
			if migrateIntegrationTranscript([]byte(raw), root) == nil {
				t.Fatal("nonqualifying transcript was accepted")
			}
		})
	}
}

func TestSerenaIntegrationTranscriptRequiresBothLivenessLeaves(t *testing.T) {
	const root = "TestMigrateSerena_PostCommitTimeoutSupervisorNotAlive_FailsLoud"
	raw := "=== RUN   " + root + "\n=== RUN   " + root + "/dead_supervisor\n--- PASS: " + root + "/dead_supervisor (0.01s)\n--- PASS: " + root + " (0.01s)\nPASS\n"
	if migrateIntegrationTranscript([]byte(raw), root) == nil {
		t.Fatal("missing unknown-liveness body was accepted")
	}
}

func TestSerenaIntegrationZeroExitDataCannotReplaceOriginalOwner(t *testing.T) {
	receipt := process.ContainedStreamReceiptV1{StartAttempted: true, RootIdentity: process.ContainedRootIdentity{Known: true, PID: 42, NativeBirthFILETIME: 7}, RootWaitKnown: true, RootExitCode: 0}
	if migrateIntegrationOriginalSucceeded(receipt) {
		t.Fatal("detached numeric exit data granted original native custody")
	}
	receipt.NativeSettlement = &process.ContainedProcessSettlement{}
	if migrateIntegrationOriginalSucceeded(receipt) {
		t.Fatal("zero-value native settlement granted original custody")
	}
}

// These values exercise DATA validation only. A parent still requires the
// independent original native owner and IO receipt before it can pass.
func TestSerenaIntegrationResultRejectsMissingAndUnclosedBody(t *testing.T) {
	const root = "TestMigrateSerena_CatalogDynamicPool_RuntimeLegacyMissing_Proceeds"
	epoch, hash := strings.Repeat("a", 64), strings.Repeat("b", 64)
	request := migrateIntegrationRequest{Nonce: strings.Repeat("c", 64), Root: root, Fixture: migrateIntegrationFile{SHA256: hash}}
	fixture := migrateIntegrationFixture{Mode: migrateIntegrationBuildMode, SourceEpoch: epoch, Commit: strings.Repeat("d", 40), Version: "1.2.3", BuildDate: "2026-12-03T00:00:00Z", Image: migrateIntegrationFile{SHA256: hash}}
	base := func() migrateIntegrationResult {
		return migrateIntegrationResult{Schema: "serena-integration-test-result-v1", Qualification: "PASS", Nonce: request.Nonce, Root: root, Mode: fixture.Mode, FixtureSHA256: hash, RootEntries: 1, RootCompleted: true, Publisher: api.IntegrationPublisherImageSnapshotV1{Purpose: buildinfo.PublisherPurposeIntegration, Image: api.PublisherImageSnapshotV1{ImageSHA256: hash, SourceEpoch: epoch, Commit: fixture.Commit, Version: fixture.Version, BuildDate: fixture.BuildDate, ResourcesClosed: true}, Native: process.PublisherNativeIncarnationV1{PrincipalSIDSHA256: hash}}, CommandProduct: binaryadmission.WindowsCanonicalEntryBuildObservationV1{SourceEpoch: epoch}, Scopes: map[string]*migrateIntegrationScopeResult{root: {Completed: true, ProviderCalls: 1, APICreated: true, Namespace: api.IntegrationStateNamespaceSnapshotV1{Origin: "private-integration", Acquired: true, OwnHandlesClosed: true, SourceEpoch: epoch, SourceCommit: fixture.Commit, PrincipalSIDSHA256: hash}}}}
	}
	if err := validateMigrateIntegrationResult(request, fixture, base()); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*migrateIntegrationResult){
		"unknown":          func(v *migrateIntegrationResult) { v.Qualification = "UNKNOWN" },
		"no entry":         func(v *migrateIntegrationResult) { v.RootEntries = 0 },
		"duplicate entry":  func(v *migrateIntegrationResult) { v.RootEntries = 2 },
		"root skip":        func(v *migrateIntegrationResult) { v.RootSkipped = true },
		"missing cleanup":  func(v *migrateIntegrationResult) { v.Scopes[root].Completed = false },
		"namespace held":   func(v *migrateIntegrationResult) { v.Scopes[root].Namespace.OwnHandlesClosed = false },
		"leaf skip":        func(v *migrateIntegrationResult) { v.Scopes[root].Skipped = true },
		"wrong source":     func(v *migrateIntegrationResult) { v.Publisher.Image.SourceEpoch = hash },
		"ordinary purpose": func(v *migrateIntegrationResult) { v.Publisher.Purpose = buildinfo.PublisherPurposeProduct },
		"no real provider": func(v *migrateIntegrationResult) { v.Scopes[root].ProviderCalls = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			v := base()
			mutate(&v)
			if validateMigrateIntegrationResult(request, fixture, v) == nil {
				t.Fatal("nonqualifying body DATA accepted")
			}
		})
	}
}

func TestSerenaIntegrationParentCaptureCloseCustody(t *testing.T) {
	const incompleteOriginal = "incomplete original before completion receive"
	for _, phase := range []string{"stderr creation refused", "terminal stderr close refused", "sync failed with both closes settled", incompleteOriginal} {
		t.Run(phase, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "stdout.txt")
			stdout, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			if phase == "sync failed with both closes settled" {
				if err := stdout.Close(); err != nil {
					t.Fatal(err)
				}
				stdout, err = os.Open(path) // FlushFileBuffers requires write access.
				if err != nil {
					t.Fatal(err)
				}
			}
			o := &migrateIntegrationParentOriginal{stdout: migrateIntegrationCapture{file: stdout}}
			t.Cleanup(func() {
				migrateIntegrationParentMu.Lock()
				migrateIntegrationRetained = slices.DeleteFunc(migrateIntegrationRetained, func(p *migrateIntegrationParentOriginal) bool { return p == o })
				migrateIntegrationParentMu.Unlock()
				for _, c := range []*migrateIntegrationCapture{&o.stdout, &o.stderr} {
					if c.file != nil && !c.closeAttempted {
						if err := c.file.Close(); err != nil {
							t.Error(err)
						}
					}
				}
			})
			stderrPath := filepath.Join(dir, "stderr.txt")
			if phase != "stderr creation refused" {
				if err := o.openStderr(stderrPath); err != nil {
					t.Fatal(err)
				}
			}
			if phase == incompleteOriginal {
				listed := func() bool {
					migrateIntegrationParentMu.Lock()
					defer migrateIntegrationParentMu.Unlock()
					return slices.Contains(migrateIntegrationRetained, o)
				}
				if listed() || o.retained {
					t.Fatal("fresh original was already retained")
				}
				request := migrateIntegrationRequest{EvidenceDirectory: dir}
				finished := make(chan migrateIntegrationOriginalResult, 1)
				finished <- o.receiveCompletion(request, migrateIntegrationFixture{}, process.ContainedStreamReceiptV1{}, nil)

				// A paused test has not received the completion yet. The next
				// admission must already see this unresolved native original.
				if !listed() || !o.retained {
					t.Fatal("unresolved original was not retained before completion receive")
				}
				if !o.stdout.closeAttempted || !o.stderr.closeAttempted || o.stdout.closeErr != nil || o.stderr.closeErr != nil {
					t.Fatal("ordinary capture handles did not both settle", o.stdout.closeErr, o.stderr.closeErr)
				}
				raw, err := os.ReadFile(filepath.Join(dir, "owner-receipt.json"))
				if err != nil {
					t.Fatal("original receipt before completion receive", err)
				}
				var report struct {
					Status         string
					NativeComplete bool `json:"native_complete"`
					IOComplete     bool `json:"io_complete"`
				}
				if err := json.Unmarshal(raw, &report); err != nil || report.Status != "UNKNOWN" || report.NativeComplete || !report.IOComplete {
					t.Fatalf("original receipt before completion receive: %+v, %v", report, err)
				}
				if result := <-finished; result.status != report.Status || result.err == nil {
					t.Fatalf("published original result: %+v", result)
				}
				return
			}
			if phase == "sync failed with both closes settled" {
				err := o.closeCaptures(true)
				if !errors.Is(err, windows.ERROR_ACCESS_DENIED) || o.retained || !o.stdout.closeAttempted || !o.stderr.closeAttempted || o.stdout.closeErr != nil || o.stderr.closeErr != nil {
					t.Fatal("sync error lost or misclassified as unresolved capture ownership", err)
				}
				return
			}

			target := &o.stderr
			if phase == "stderr creation refused" {
				if err := os.WriteFile(stderrPath, nil, 0600); err != nil {
					t.Fatal(err)
				}
				target = &o.stdout
			}
			const protect = 2 // HANDLE_FLAG_PROTECT_FROM_CLOSE
			handle := windows.Handle(target.file.Fd())
			if err := windows.SetHandleInformation(handle, protect, protect); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				// Only this fixture may remove the protection imposed on its exact handle.
				if err := windows.SetHandleInformation(handle, protect, 0); err != nil {
					t.Error(err)
				} else if target.closeAttempted {
					if err := windows.CloseHandle(handle); err != nil {
						t.Error(err)
					}
				}
			})

			if phase == "stderr creation refused" {
				err = o.openStderr(stderrPath)
				if !errors.Is(err, os.ErrExist) || o.stderr.file != nil || o.receipt.StartAttempted {
					t.Fatal("partial acquisition lost its original open failure or started work", err)
				}
			} else {
				err = o.closeCaptures(true)
				if !o.stdout.closeAttempted || o.stdout.closeErr != nil {
					t.Fatal("sibling capture did not settle", o.stdout.closeErr)
				}
			}
			migrateIntegrationParentMu.Lock()
			found := slices.Contains(migrateIntegrationRetained, o)
			migrateIntegrationParentMu.Unlock()
			if !found || !o.retained || !target.closeAttempted || target.uncertainHandle != uintptr(handle) || target.closeErr == nil || !errors.Is(err, target.closeErr) {
				t.Fatal("failed native capture close lost its original handle, cause, or parent ownership", err)
			}
			firstErr := target.closeErr
			if target.close() != firstErr || target.uncertainHandle != uintptr(handle) {
				t.Fatal("a later close replaced the original uncertainty")
			}
		})
	}
}

func TestSerenaIntegrationRequestReadsBoundedOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "request.json")
	const limit = 64 << 10
	payload := strings.Repeat("x", limit)
	if err := os.WriteFile(path, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	raw, err := readMigrateIntegrationRequest(path)
	if err != nil || string(raw) != payload {
		t.Fatal("request bytes at the limit", err)
	}
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = readMigrateIntegrationBytes(path, before, func(path string) (*os.File, error) {
		if err := os.Rename(path, path+".original"); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, []byte(payload), 0600); err != nil {
			return nil, err
		}
		if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
			return nil, err
		}
		return os.Open(path)
	})
	if raw != nil || err == nil || !strings.Contains(err.Error(), "changed before read") {
		t.Fatal("request accepted a same-size, same-time replacement", err)
	}
	if err := os.Truncate(path, limit+1); err != nil {
		t.Fatal(err)
	}
	if raw, err := readMigrateIntegrationRequest(path); raw != nil || err == nil {
		t.Fatal("request admitted more than its declared bound")
	}
	pin := migrateIntegrationFile{Path: path, Bytes: limit + 1, SHA256: strings.Repeat("0", 64)}
	if raw, err := readMigrateIntegrationFile(pin, limit+1); raw != nil || err == nil {
		t.Fatal("fixture bytes were admitted without the required SHA-256")
	}
}

func TestSerenaIntegrationImageBindsAllBytesOfOneStableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image.exe")
	body := make([]byte, 96<<10)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	pin := migrateIntegrationFile{Path: path, Bytes: int64(len(body)), SHA256: migrateIntegrationDigest(body)}
	writer, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := readMigrateIntegrationImage(pin)
	_, writeErr := writer.WriteAt([]byte{1}, pin.Bytes-1)
	closeErr := writer.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatal(errors.Join(writeErr, closeErr))
	}
	if !errors.Is(readErr, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("image admitted with writable original: %v", readErr)
	}
	if _, err = readMigrateIntegrationImage(pin); err == nil || !strings.Contains(err.Error(), "exact pin") {
		t.Fatalf("changed final image byte escaped the full-image digest: %v", err)
	}
	body[len(body)-1] = 1
	pin.SHA256 = migrateIntegrationDigest(body)
	if _, err = readMigrateIntegrationImage(pin); err == nil || strings.Contains(err.Error(), "exact pin") {
		t.Fatalf("matched digest of malformed PE did not reach identity validation: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("original image handle remained open after refusal: %v", err)
	}
}
