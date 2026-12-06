//go:build windows

package cli

import (
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/buildinfo"
	"mcp-local-hub/internal/process"
)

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
