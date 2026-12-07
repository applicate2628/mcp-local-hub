package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/vcpkgmcp/boundedio"
)

const maxIntegrationPublisherBytes = 64 << 20

// This reports captured-byte identity only. The in-process integration issuer
// additionally requires compiled Source metadata and the real native image.
func runIntegrationPublisherValidation(options validatorOptions, stdout, stderr io.Writer) int {
	info, err := os.Lstat(options.integrationPublisher)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxIntegrationPublisherBytes {
		fmt.Fprintln(stderr, "INTEGRATION_PUBLISHER_IMAGE_INVALID", err)
		return 1
	}
	raw, err := readIntegrationPublisher(options.integrationPublisher, info, boundedio.OpenRegular)
	if err != nil {
		fmt.Fprintln(stderr, "INTEGRATION_PUBLISHER_IMAGE_CHANGED", err)
		return 1
	}
	parsed, err := binaryadmission.ParseWindowsIntegrationPublisherSourceIdentity(raw)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if parsed.Version != options.expectedVersion || parsed.Commit != options.expectedCommit ||
		parsed.BuildDate != options.expectedBuildDate || parsed.SourceEpoch != options.expectedSourceEpoch {
		fmt.Fprintln(stderr, "INTEGRATION_PUBLISHER_SOURCE_DRIFT")
		return 1
	}
	digest := sha256.Sum256(raw)
	result := struct {
		Schema      string                              `json:"schema"`
		Purpose     string                              `json:"purpose"`
		Role        binaryadmission.WindowsArtifactRole `json:"role"`
		Version     string                              `json:"version"`
		Commit      string                              `json:"commit"`
		BuildDate   string                              `json:"build_date"`
		SourceEpoch string                              `json:"source_epoch"`
		Machine     uint16                              `json:"machine"`
		Subsystem   uint16                              `json:"subsystem"`
		SHA256      string                              `json:"sha256"`
	}{"windows-integration-publisher-identity-v1", "serena-integration-v1", parsed.Role,
		parsed.Version, parsed.Commit, parsed.BuildDate, parsed.SourceEpoch,
		parsed.Machine, parsed.Subsystem, hex.EncodeToString(digest[:])}
	if err = json.NewEncoder(stdout).Encode(result); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func readIntegrationPublisher(path string, before os.FileInfo, open func(string) (boundedio.RegularFile, error)) (raw []byte, err error) {
	// On Windows Lstat resolves its file ID lazily. Pin it before opening for data.
	if !os.SameFile(before, before) {
		return nil, errors.New("publisher file identity unavailable")
	}
	file, err := open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			raw, err = nil, errors.Join(err, closeErr)
		}
	}()
	held, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !held.Mode().IsRegular() || held.Size() <= 0 || held.Size() > maxIntegrationPublisherBytes ||
		!os.SameFile(before, held) || held.Size() != before.Size() || !held.ModTime().Equal(before.ModTime()) {
		return nil, errors.New("publisher identity or size changed before read")
	}
	// An exact file reaches EOF one byte short of this bounded buffer.
	raw = make([]byte, held.Size()+1)
	n, readErr := io.ReadFull(file, raw)
	if int64(n) != held.Size() || !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return nil, errors.Join(errors.New("publisher size changed or read failed"), readErr)
	}
	after, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !after.Mode().IsRegular() || !os.SameFile(held, after) || after.Size() != held.Size() || !after.ModTime().Equal(held.ModTime()) {
		return nil, errors.New("publisher identity or size changed during read")
	}
	return raw[:n], nil
}
