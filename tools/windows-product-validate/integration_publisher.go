package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"mcp-local-hub/internal/binaryadmission"
)

// This reports captured-byte identity only. The in-process integration issuer
// additionally requires compiled Source metadata and the real native image.
func runIntegrationPublisherValidation(options validatorOptions, stdout, stderr io.Writer) int {
	info, err := os.Lstat(options.integrationPublisher)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 64<<20 {
		fmt.Fprintln(stderr, "INTEGRATION_PUBLISHER_IMAGE_INVALID", err)
		return 1
	}
	raw, err := os.ReadFile(options.integrationPublisher)
	if err != nil || int64(len(raw)) != info.Size() {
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
