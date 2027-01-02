package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectedTrailInputsHeldDuringValidationAndRun(t *testing.T) {
	ctx := context.Background()
	p, published := connectedTrailGuardFixture(t)
	var checks int
	var heldCtx context.Context
	p.proof = &connectedTrailPackageProof{packagePin: p.pin(), files: []string{connectedTrailPublicBin}, revalidate: func(ctx context.Context) error {
		checks++
		_, err := readConnectedTrailPackage(ctx, p.Installation, published)
		return err
	}}
	err := p.WithInputsHeld(ctx, func(ctx context.Context) error {
		heldCtx = ctx
		approved, err := HeldTrailModulePaths(ctx, p.Installation)
		if err != nil || len(approved) != 1 || approved[0] != connectedTrailPublicBin {
			t.Fatalf("held paths = %v, err = %v", approved, err)
		}
		approved[0] = "untrusted.js"
		if current, err := HeldTrailModulePaths(ctx, p.Installation); err != nil || len(current) != 1 || current[0] != connectedTrailPublicBin {
			t.Fatalf("caller changed the held paths: %v, %v", current, err)
		}
		if _, err := HeldTrailModulePaths(ctx, filepath.Dir(p.Installation)); !errors.Is(err, ErrConnectedTrailPackageUnverified) {
			t.Fatalf("foreign installation received held paths: %v", err)
		}
		if err := p.Validate(ctx); err != nil {
			return err
		}
		for _, input := range []string{p.NodeExecutable, p.GitExecutable, p.PackageEntrypoint} {
			if _, err := os.ReadFile(input); err != nil {
				t.Errorf("ordinary reader did not share the held input: %v", err)
			}
			if err := os.WriteFile(input, []byte("modified"), 0o600); err == nil {
				t.Errorf("writer changed held input %q", filepath.Base(input))
			}
		}
		parent := filepath.Dir(p.Installation)
		if err := os.Rename(parent, parent+"-moved"); err == nil {
			t.Error("renamed a parent of the held package")
		}
		return os.WriteFile(filepath.Join(p.TrailHome, "allowed-output"), []byte("output"), 0o600)
	})
	if err != nil || checks != 3 {
		t.Fatalf("held validation and application did not settle: checks=%d err=%v", checks, err)
	}
	if err := p.Validate(heldCtx); err == nil || !strings.Contains(err.Error(), "already been released") {
		t.Fatalf("escaped held context still validates after release: %v", err)
	}
	if _, err := HeldTrailModulePaths(heldCtx, p.Installation); !errors.Is(err, ErrConnectedTrailPackageUnverified) {
		t.Fatalf("released guard disclosed held paths: %v", err)
	}
	if err := os.WriteFile(p.PackageEntrypoint, []byte("after release"), 0o600); err != nil {
		t.Fatalf("input handle was not released: %v", err)
	}
	parent := filepath.Dir(p.Installation)
	if err := os.Rename(parent, parent+"-moved"); err != nil {
		t.Fatalf("ancestor handle was not released: %v", err)
	}
}

func TestConnectedTrailInputsHeldRejectsExtraNamespaceEntryOnReadback(t *testing.T) {
	p, published := connectedTrailGuardFixture(t)
	p.proof = &connectedTrailPackageProof{packagePin: p.pin(), revalidate: func(ctx context.Context) error {
		_, err := readConnectedTrailPackage(ctx, p.Installation, published)
		return err
	}}
	callbackFailure := errors.New("fixture callback failure")
	additional := filepath.Join(p.Installation, "node_modules", "added.js")
	err := p.WithInputsHeld(context.Background(), func(context.Context) error {
		if err := os.WriteFile(additional, []byte("new child"), 0o600); err != nil {
			t.Fatalf("fixture could not create a new ordinary child: %v", err)
		}
		return callbackFailure
	})
	if !errors.Is(err, callbackFailure) || !errors.Is(err, ErrConnectedTrailPackageUnverified) || !strings.Contains(err.Error(), "differs from the retained identity") {
		t.Fatalf("readback did not preserve both callback and namespace errors: %v", err)
	}
	if err := os.WriteFile(p.PackageEntrypoint, []byte("after release"), 0o600); err != nil {
		t.Fatalf("input handle was not released after failed readback: %v", err)
	}
}

func connectedTrailGuardFixture(t *testing.T) (*ConnectedTrailPackage, map[string]connectedTrailPackageEntry) {
	t.Helper()
	root := t.TempDir()
	installation := filepath.Join(root, "provider", "trail-code")
	p := &ConnectedTrailPackage{
		NodeExecutable:    filepath.Join(root, "node.exe"),
		GitExecutable:     filepath.Join(root, "git.exe"),
		Installation:      installation,
		PackageEntrypoint: filepath.Join(installation, filepath.FromSlash(connectedTrailPublicBin)),
		TrailHome:         filepath.Join(root, "home"),
		Version:           "1.2.3",
	}
	for _, dir := range []string{filepath.Dir(p.PackageEntrypoint), p.TrailHome, filepath.Join(installation, "node_modules")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const body = "immutable fixture"
	for _, path := range []string{p.NodeExecutable, p.GitExecutable, p.PackageEntrypoint, filepath.Join(installation, "node_modules", "dependency.js")} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	digest := sha256.Sum256([]byte(body))
	return p, map[string]connectedTrailPackageEntry{
		"dist":                  {directory: true},
		"dist/bin":              {directory: true},
		connectedTrailPublicBin: {size: int64(len(body)), digest: hex.EncodeToString(digest[:])},
	}
}
