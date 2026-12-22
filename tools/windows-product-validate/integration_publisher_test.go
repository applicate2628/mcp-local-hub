package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/vcpkgmcp/boundedio"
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

type observedPublisherRead struct {
	boundedio.RegularFile
	beforeRead func()
	readBytes  int
	maxRequest int
	closed     bool
	closeErr   error
}

func (f *observedPublisherRead) Read(p []byte) (int, error) {
	if f.beforeRead != nil {
		f.beforeRead()
		f.beforeRead = nil
	}
	f.maxRequest = max(f.maxRequest, len(p))
	n, err := f.RegularFile.Read(p)
	f.readBytes += n
	return n, err
}

func (f *observedPublisherRead) Close() error {
	f.closed = true
	return errors.Join(f.RegularFile.Close(), f.closeErr)
}

func TestIntegrationPublisherReadsOnlyStableBoundedFile(t *testing.T) {
	for _, mode := range []string{"stable", "same size replacement before open", "growth during read", "metadata drift during read", "close failure"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "publisher.exe")
			const content = "original bytes"
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			stamp := time.Unix(1_700_000_000, 0)
			if err := os.Chtimes(path, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			closeFailure := errors.New("fixture close failure")
			var file *observedPublisherRead
			raw, err := readIntegrationPublisher(path, before, func(path string) (boundedio.RegularFile, error) {
				if mode == "same size replacement before open" {
					if err := os.Rename(path, path+".original"); err != nil {
						return nil, err
					}
					if err := os.WriteFile(path, []byte(content), 0600); err != nil {
						return nil, err
					}
					if err := os.Chtimes(path, stamp, stamp); err != nil {
						return nil, err
					}
				}
				opened, err := boundedio.OpenRegular(path)
				if err != nil {
					return nil, err
				}
				file = &observedPublisherRead{RegularFile: opened}
				switch mode {
				case "growth during read":
					file.beforeRead = func() {
						if err := os.Truncate(path, int64(len(content)+8192)); err != nil {
							t.Fatal(err)
						}
					}
				case "metadata drift during read":
					file.beforeRead = func() {
						later := stamp.Add(time.Hour)
						if err := os.Chtimes(path, later, later); err != nil {
							t.Fatal(err)
						}
					}
				case "close failure":
					file.closeErr = closeFailure
				}
				return file, nil
			})
			if file == nil || !file.closed || file.maxRequest > len(content)+1 {
				t.Fatal("opened file was not bounded and closed", err)
			}
			if mode == "stable" {
				if err != nil || string(raw) != content || file.readBytes != len(content) {
					t.Fatal("stable original was not admitted", err)
				}
				return
			}
			if raw != nil || err == nil {
				t.Fatal("unstable or failed original produced usable bytes")
			}
			switch mode {
			case "same size replacement before open":
				if file.readBytes != 0 {
					t.Fatal("read bytes from a same-metadata replacement", file.readBytes)
				}
			case "growth during read":
				if file.readBytes != len(content)+1 {
					t.Fatal("growth did not stop at exactly one sentinel byte", file.readBytes)
				}
			case "close failure":
				if !errors.Is(err, closeFailure) {
					t.Fatal("original close cause lost", err)
				}
			}
		})
	}
}

func TestIntegrationPublisherRejectsInvalidFileBeforeParsing(t *testing.T) {
	dir := t.TempDir()
	empty, oversized := filepath.Join(dir, "empty.exe"), filepath.Join(dir, "oversized.exe")
	for _, path := range []string{empty, oversized} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Truncate(oversized, maxIntegrationPublisherBytes+1); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, empty, oversized} {
		var out, diagnostic bytes.Buffer
		if runIntegrationPublisherValidation(validatorOptions{integrationPublisher: path}, &out, &diagnostic) != 1 || out.Len() != 0 || !strings.Contains(diagnostic.String(), "INTEGRATION_PUBLISHER_IMAGE_INVALID") {
			t.Fatal("invalid input reached the parser or emitted an identity", diagnostic.String())
		}
	}
}
