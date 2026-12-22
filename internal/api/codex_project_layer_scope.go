package api

import (
	"context"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"

	"mcp-local-hub/internal/clients"
)

type codexProjectLayerVisit = func(rootID, workingID string, read func(int) ([]byte, bool, error)) error
type codexProjectLayerNativeRead = func(int) (data []byte, present bool, fileID string, err error)
type codexProjectLayerNativeVisit = func(rootID, workingID string, read codexProjectLayerNativeRead) error

// Bind the client's already selected lexical list, without discovering another.
// A platform still has to qualify these exact objects with its original owners.
func bindCodexProjectLayerCandidates(root, workingDir string, expected []string) ([]string, error) {
	if !managedRegistrationCleanAbsolutePath(root) || !managedRegistrationCleanAbsolutePath(workingDir) ||
		len(expected) == 0 {
		return nil, clients.ErrCodexLayerRootUnresolved
	}
	parts := make([]string, 0, len(expected)-1)
	var parent string
	for i, path := range expected {
		dir := filepath.Dir(filepath.Dir(path))
		if strings.IndexByte(path, 0) >= 0 || path != filepath.Join(dir, ".codex", "config.toml") {
			return nil, clients.ErrCodexLayerRootUnresolved
		}
		if i == 0 {
			if dir != root {
				return nil, clients.ErrCodexLayerRootUnresolved
			}
		} else {
			if dir == parent || filepath.Dir(dir) != parent {
				return nil, clients.ErrCodexLayerRootUnresolved
			}
			parts = append(parts, filepath.Base(dir))
		}
		parent = dir
	}
	if parent != workingDir {
		return nil, clients.ErrCodexLayerRootUnresolved
	}
	return parts, nil
}

// Physical identities are opaque within the verified native scope. A valid
// spelling alone is not evidence. The two native owners derive the values.
func codexProjectLayerObjectDomain(id string) string {
	domain, value, ok := strings.Cut(id, ":")
	if !ok || (domain != "posix-file-object-v1" && domain != "windows-file-object-v1") ||
		len(value) != 64 || strings.ToLower(value) != value {
		return ""
	}
	if _, err := hex.DecodeString(value); err != nil {
		return ""
	}
	return domain
}

type codexProjectLayerOrigin struct {
	settled     *string
	beforeClose func(string) error
}

// The platform lends an active synchronous scope, transferring each borrowed
// buffer for wiping here. It returns any error closing original resources.
// Never retain the reader, identities as permission, or an unverified result.
func runCodexProjectLayerBytes(ctx context.Context, root, workingDir string, expected []string, platform func(context.Context, string, []string, []string, codexProjectLayerNativeVisit) error, visit codexProjectLayerVisit, origin ...codexProjectLayerOrigin) error {
	if len(origin) > 1 {
		return clients.ErrCodexLayerRootUnresolved
	}
	var proof codexProjectLayerOrigin
	if len(origin) == 1 {
		proof = origin[0]
		if proof.settled != nil {
			*proof.settled = ""
		}
	}
	bindOrigin := proof.settled != nil || proof.beforeClose != nil
	var transcript []string
	var digest string
	if ctx == nil || platform == nil || visit == nil || len(expected) >= clients.CodexConfigMaxPathComponents {
		return clients.ErrCodexLayerRootUnresolved
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	expected = append([]string(nil), expected...)
	parts, err := bindCodexProjectLayerCandidates(root, workingDir, expected)
	if err != nil {
		return err
	}

	refusal := func(reason string) error {
		return fmt.Errorf("%w: %s", clients.ErrCodexLayerRootUnresolved, reason)
	}
	entered := false
	var bodyErr error
	err = platform(ctx, root, parts, expected, func(rootID, workingID string, read codexProjectLayerNativeRead) (err error) {
		defer func() {
			if bodyErr == nil {
				bodyErr = err
			}
		}()
		if entered {
			return refusal("project scope entered twice")
		}
		entered = true
		domain := codexProjectLayerObjectDomain(rootID)
		if read == nil || domain == "" || codexProjectLayerObjectDomain(workingID) != domain ||
			(rootID == workingID) != (root == workingDir) {
			return refusal("project directory identities are incomplete or inconsistent")
		}
		if bindOrigin {
			transcript = []string{"managed-registration/codex-project-layer-origin/v1", rootID, workingID}
		}
		active, next := true, 0
		var borrowed []byte
		var readErr error
		seen := make(map[string]struct{}, len(expected))
		defer func() {
			active = false
			zeroStateSecretBytes(borrowed)
		}()
		err = visit(rootID, workingID, func(i int) ([]byte, bool, error) {
			if !active {
				return nil, false, refusal("project layer reader has left its scope")
			}
			zeroStateSecretBytes(borrowed)
			borrowed = nil
			if readErr == nil {
				readErr = ctx.Err()
			}
			if readErr == nil && (i != next || i >= len(expected)) {
				readErr = refusal("project layers must be read once in order")
			}
			if readErr != nil {
				return nil, false, readErr
			}
			data, present, id, readErrAt := read(i)
			readErr = readErrAt
			if readErr == nil {
				readErr = ctx.Err()
			}
			_, duplicate := seen[id]
			if readErr == nil && (len(data) > maxStateFileBytes ||
				(!present && (data != nil || id != "")) ||
				(present && (codexProjectLayerObjectDomain(id) != domain || duplicate))) {
				readErr = refusal("project layer image or physical identity is invalid")
			}
			if readErr != nil {
				zeroStateSecretBytes(data)
				return nil, false, readErr
			}
			if present {
				seen[id] = struct{}{}
			}
			if bindOrigin {
				if present {
					transcript = append(transcript, "present", id, ManifestHashContent(data))
				} else {
					transcript = append(transcript, "absent")
				}
			}
			borrowed = data
			next++
			return data, present, nil
		})
		if err != nil {
			return err
		}
		if readErr != nil {
			return readErr
		}
		if next != len(expected) {
			return refusal("project layer observation is incomplete")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		active = false
		zeroStateSecretBytes(borrowed)
		borrowed = nil
		if bindOrigin {
			digest = managedRegistrationRuntimeHash(transcript...)
		}
		if proof.beforeClose != nil {
			if err := proof.beforeClose(digest); err != nil {
				return err
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return err
	}
	if !entered {
		return refusal("native project scope did not enter")
	}
	if bodyErr != nil {
		return bodyErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if proof.settled != nil {
		*proof.settled = digest
	}
	return nil
}

// The cross-package composition passes only the borrowed reader to the TOML
// classifier. The private observation visitor sees native IDs while live;
// facts never grant permission. Any outer error invalidates optional evidence.
func withCodexHTTPAliasProjectLayerFacts(ctx context.Context, logical, root, workingDir string, owner func(context.Context, string, string, []string, codexProjectLayerVisit) error, visit func(string, string, clients.CodexHTTPAliasProjectObservation) error) error {
	if owner == nil || visit == nil {
		return clients.ErrCodexLayerRootUnresolved
	}
	return clients.WithCodexHTTPAliasProjectLayers(ctx, logical, root, workingDir, func(ctx context.Context, root, workingDir string, expected []string, classify clients.CodexHTTPAliasProjectClassifier) error {
		return owner(ctx, root, workingDir, expected, func(rootID, workingID string, read func(int) ([]byte, bool, error)) error {
			facts, err := classify(read)
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return visit(rootID, workingID, facts)
		})
	})
}

// withManagedCodexAliasProjectOrigin is shared by the first relocation and by
// the read-only repeat comparison. The owner must already hold global scope.
// beforeClose observes one complete project image, not a promise against
// subsequent, independent edits. Its result is discarded on any outer error.
func withManagedCodexAliasProjectOrigin(ctx context.Context, logical, root, workingDir, globalPath string, beforeClose func(string) error) (string, error) {
	var digest string
	err := withCodexHTTPAliasProjectLayerFacts(ctx, logical, root, workingDir, func(ctx context.Context, root, workingDir string, expected []string, visit codexProjectLayerVisit) error {
		for _, candidate := range expected {
			if sameInstallPath(globalPath, candidate) {
				return clients.ErrCodexLayerRootUnresolved
			}
		}
		return runCodexProjectLayerBytes(ctx, root, workingDir, expected, withCodexProjectLayerBytesPlatform, visit, codexProjectLayerOrigin{settled: &digest, beforeClose: beforeClose})
	}, func(_, _ string, facts clients.CodexHTTPAliasProjectObservation) error {
		if !facts.LogicalStdioPresent || facts.LogicalHTTPPresent || facts.PhysicalAliasPresent {
			return clients.ErrCodexLayerRootUnresolved
		}
		return nil
	})
	return digest, err
}
