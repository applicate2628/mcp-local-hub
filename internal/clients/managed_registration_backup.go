package clients

import (
	"context"
	"path/filepath"
	"strings"
)

// managedRegistrationBackupLocation derives the only backup directory and
// leaf accepted for an opaque backup identity. It performs no filesystem
// lookup: the request-scoped BackupIO owns no-follow object validation.
func managedRegistrationBackupLocation(configPath string, id ManagedRegistrationBackupID) (parentDir string, leaf string, ok bool) {
	parsed, err := ParseManagedRegistrationBackupID(id.String())
	if err != nil || parsed != id {
		return "", "", false
	}
	configAbs, err := filepath.Abs(configPath)
	if err != nil {
		return "", "", false
	}
	configAbs = filepath.Clean(configAbs)
	leaf = id.String()
	if !strings.HasPrefix(leaf, filepath.Base(configAbs)+backupSuffixPrefix) {
		return "", "", false
	}
	return filepath.Dir(configAbs), leaf, true
}

func readManagedRegistrationBackup(ctx context.Context, backupIO ManagedRegistrationBackupIO, configPath string, id ManagedRegistrationBackupID, expectedSHA256 string) ([]byte, error) {
	if ctx == nil || backupIO == nil || expectedSHA256 == "" || ctx.Err() != nil {
		return nil, managedRegistrationError(ManagedRegistrationFailureBackupReferenceInvalid)
	}
	parentDir, leaf, ok := managedRegistrationBackupLocation(configPath, id)
	if !ok {
		return nil, managedRegistrationError(ManagedRegistrationFailureBackupReferenceInvalid)
	}
	contents, err := backupIO.Read(ctx, parentDir, leaf, expectedSHA256)
	if err != nil || managedRegistrationBytesSHA256(contents).String() != expectedSHA256 {
		clear(contents)
		return nil, managedRegistrationError(ManagedRegistrationFailureBackupReferenceInvalid)
	}
	return contents, nil
}
