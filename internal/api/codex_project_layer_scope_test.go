package api

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/clients"
)

func TestCodexProjectLayerFactsUseOwnerScope(t *testing.T) {
	const logical = "fixture"
	const logicalTOML = "[mcp_servers.fixture]\ncommand = \"example\"\n"
	const aliasTOML = "[mcp_servers.fixture-mcphub]\nurl = \"http://127.0.0.1:9250/mcp\"\n"

	// A controlled owner double supplies images independently of path I/O.
	// This proves only the common scope protocol and parser, not native admission.
	root := filepath.Join(t.TempDir(), "declared-project")
	working := filepath.Join(root, "child")
	id := func(v string) string { return "posix-file-object-v1:" + strings.Repeat(v, 64) }
	closeErr := errors.New("fixture original owner close unconfirmed")
	originalWriteErr := errors.New("fixture original writer failed")
	linkProofErr := errors.New("fixture native leaf did not prove single-link identity")
	for _, tc := range []struct {
		name, rootTOML string
		duplicate      bool
		missing        bool
		noSingleLink   bool
		closeErr       error
		writeErr       error
		wantErr        error
		wantReads      int
		wantVisits     int
	}{
		{name: "facts only after covering both ordered layers", rootTOML: logicalTOML, wantReads: 2, wantVisits: 1},
		{name: "invalid TOML stops without a partial observation", rootTOML: "[mcp_servers", writeErr: originalWriteErr, wantErr: clients.ErrCodexLayerParseFailed, wantReads: 1},
		{name: "duplicate physical layer is not two observations", rootTOML: logicalTOML, duplicate: true, wantErr: clients.ErrCodexLayerRootUnresolved, wantReads: 2},
		{name: "unconfirmed original close is a refusal", rootTOML: logicalTOML, closeErr: closeErr, wantErr: closeErr, wantReads: 2, wantVisits: 1},
		{name: "original write failure is returned unchanged", rootTOML: logicalTOML, writeErr: originalWriteErr, wantErr: originalWriteErr, wantReads: 2, wantVisits: 1},
		{name: "proved absence is bound without an image", rootTOML: logicalTOML, missing: true, wantReads: 2, wantVisits: 1},
		{name: "missing single-link proof leaves only the original write", noSingleLink: true, wantErr: linkProofErr, wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outstanding := [][]byte{[]byte(tc.rootTOML), []byte(aliasTOML)}
			if tc.missing {
				outstanding[1] = nil
			}
			reads, visits, writes := 0, 0, 0
			var digest string
			inOwner, wroteInOwner := false, false
			owner := func(ctx context.Context, root, workingDir string, expected []string, visit codexProjectLayerVisit) error {
				return runCodexProjectLayerBytes(ctx, root, workingDir, expected, func(_ context.Context, actualRoot string, parts, paths []string, enter codexProjectLayerNativeVisit) error {
					if actualRoot != root || workingDir != working || len(parts) != 1 || parts[0] != "child" ||
						len(paths) != 2 || paths[0] != filepath.Join(root, ".codex", "config.toml") ||
						paths[1] != filepath.Join(working, ".codex", "config.toml") {
						t.Fatal("native owner did not receive the exact bounded project sequence")
					}
					inOwner = true
					defer func() { inOwner = false }()
					err := enter(id("1"), id("2"), func(i int) ([]byte, bool, string, error) {
						if i != reads || i >= len(outstanding) {
							t.Fatal("native owner was asked to repeat or leave its sequence")
						}
						if i != 0 && !bytes.Equal(outstanding[i-1], make([]byte, len(outstanding[i-1]))) {
							t.Fatal("previous borrowed image was retained")
						}
						reads++
						if tc.noSingleLink {
							return nil, false, "", linkProofErr
						}
						if i == 1 && tc.missing {
							return nil, false, "", nil
						}
						fileID := id("3")
						if i == 1 && !tc.duplicate {
							fileID = id("4")
						}
						return outstanding[i], true, fileID, nil
					})
					return errors.Join(err, tc.closeErr)
				}, visit, codexProjectLayerOrigin{settled: &digest})
			}
			var observationErr error
			gotOrigin, err := writeWithOptionalCodexProjectOrigin(func() error {
				writes++
				wroteInOwner = inOwner
				return tc.writeErr
			}, func(write func() error) (string, error) {
				observationErr = withCodexHTTPAliasProjectLayerFacts(t.Context(), logical, root, working, owner, func(rootID, workID string, facts clients.CodexHTTPAliasProjectObservation) error {
					visits++
					if rootID != id("1") || workID != id("2") || !facts.LogicalStdioPresent || facts.LogicalHTTPPresent || facts.PhysicalAliasPresent == tc.missing {
						t.Fatalf("wrong live observation: %#v", facts)
					}
					return write()
				})
				return digest, observationErr
			})
			if !errors.Is(observationErr, tc.wantErr) || err != tc.writeErr || reads != tc.wantReads || visits != tc.wantVisits || writes != 1 || wroteInOwner != (tc.wantVisits == 1) {
				t.Fatalf("read/visit/write = %d/%d/%d, observation/writer errors = %v/%v", reads, visits, writes, observationErr, err)
			}
			var wantOrigin string
			if tc.wantErr == nil {
				parts := []string{"managed-registration/codex-project-layer-origin/v1", id("1"), id("2"), "present", id("3"), ManifestHashContent([]byte(logicalTOML))}
				if tc.missing {
					parts = append(parts, "absent")
				} else {
					parts = append(parts, "present", id("4"), ManifestHashContent([]byte(aliasTOML)))
				}
				wantOrigin = managedRegistrationRuntimeHash(parts...)
			}
			if gotOrigin != wantOrigin || digest != wantOrigin {
				t.Fatal("scope exported absent, partial, or unconfirmed first-project evidence")
			}
			for _, data := range outstanding[:reads] {
				if !bytes.Equal(data, make([]byte, len(data))) {
					t.Fatal("borrowed image survived the observation")
				}
			}
		})
	}
}
