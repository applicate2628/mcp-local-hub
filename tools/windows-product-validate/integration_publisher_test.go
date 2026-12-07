package main

import (
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestIntegrationPublisherModeCannotMixOrdinaryAdmission(t *testing.T) {
	args := []string{"--integration-publisher", filepath.Join(t.TempDir(), "cli.test.exe"),
		"--expected-version", "0.4.65", "--expected-commit", strings.Repeat("a", 40),
		"--expected-build-date", "2026-12-03T00:00:00Z", "--expected-source-epoch", strings.Repeat("b", 64)}
	if _, ok := parseOptions(args, io.Discard); !ok {
		t.Fatal("complete integration mode refused")
	}
	for _, extra := range [][]string{
		{"--candidate", "mcphub.exe"},
		{"--source-root", t.TempDir()},
		{"--validate-entry-set-build", filepath.Join(t.TempDir(), "mcphub.exe")},
	} {
		combined := append(append([]string(nil), args...), extra...)
		if _, ok := parseOptions(combined, io.Discard); ok {
			t.Fatalf("mixed mode accepted: %v", extra)
		}
	}
	if _, ok := parseOptions(args[:len(args)-2], io.Discard); ok {
		t.Fatal("integration mode without Source epoch accepted")
	}
}
