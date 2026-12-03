package clients

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type auditManagedBackupDisk struct{ afterRead func() }

func (auditManagedBackupDisk) Create(_ context.Context, parent, leaf string, b []byte, sha string) (ManagedRegistrationBackupCreateReceipt, error) {
	if managedRegistrationBytesSHA256(b).String() != sha {
		return ManagedRegistrationBackupCreateReceipt{}, errors.New("test receipt checksum mismatch")
	}
	f, err := os.OpenFile(filepath.Join(parent, leaf), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return ManagedRegistrationBackupCreateReceipt{}, err
	}
	n, err := f.Write(b)
	if n != len(b) && err == nil {
		err = io.ErrShortWrite
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return ManagedRegistrationBackupCreateReceipt{}, err
	}
	return ManagedRegistrationBackupCreateReceipt{Disposition: ManagedRegistrationBackupCommitted, CleanupDisposition: ManagedRegistrationBackupCleanupNotRequired}, nil
}
func (a auditManagedBackupDisk) Read(_ context.Context, parent, leaf, sha string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(parent, leaf))
	if err != nil {
		return nil, err
	}
	if managedRegistrationBytesSHA256(b).String() != sha {
		return nil, errors.New("test readback checksum mismatch")
	}
	if a.afterRead != nil {
		a.afterRead()
	}
	return b, nil
}
func TestAuditManagedRegistrationKeepsJournaledBackup(t *testing.T) {
	for _, m := range []struct {
		name    string
		shift   time.Duration
		perturb string
	}{{"normal", -24 * time.Hour, ""}, {"older-name-newer-mtime", 24 * time.Hour, ""}, {"unavailable-after-journal", 24 * time.Hour, "remove"}, {"edited-after-journal", 24 * time.Hour, "edit"}, {"cancel-after-reread", 24 * time.Hour, "cancel"}} {
		t.Run(m.name, func(t *testing.T) {
			d := t.TempDir()
			p := filepath.Join(d, "config.toml")
			initial := []byte("[mcp_servers.managed_fixture]\nurl = \"http://127.0.0.1:47511/mcp\"\ntool_timeout_sec = 15\n")
			if err := os.WriteFile(p, initial, 0600); err != nil {
				t.Fatal(err)
			}
			older := p + backupSuffixPrefix + "20000101-010101"
			if err := os.WriteFile(older, []byte("prior backup"), 0600); err != nil {
				t.Fatal(err)
			}
			stamp := time.Now().Add(m.shift)
			if err := os.Chtimes(older, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			l := newLockingClient(&codexCLI{path: p})
			managed := requireW10ManagedRegistrationClient(t, l)
			before, err := managed.SnapshotManagedRegistration(ctx, "managed_fixture")
			if err != nil {
				t.Fatal(err)
			}
			desired := MCPEntry{Name: "managed_fixture", URL: "http://127.0.0.1:47512/mcp", ToolTimeoutSec: 15}
			target, err := ManagedRegistrationTargetFingerprint(desired, false)
			if err != nil {
				t.Fatal(err)
			}
			var journaled string
			result := managed.ConditionalManagedRegistrationMutation(ctx, ManagedRegistrationMutationRequest{
				EntryName: desired.Name, ExpectedConfigSHA256: before.ConfigSHA256, ExpectedEntrySHA256: before.EntrySHA256, ExpectedConfigPathSHA256: before.ConfigPathSHA256, ExpectedEntryKeySHA256: before.EntryKeySHA256, ExpectedBaseline: before, ExpectedTargetSHA256: target, Desired: desired, BackupKeepN: 1, BackupIO: auditManagedBackupDisk{afterRead: func() {
					if m.perturb == "cancel" && journaled != "" {
						cancel()
					}
				}},
				BeforeWrite: func(prep ManagedRegistrationMutationPreparation) error {
					parent, leaf, ok := managedRegistrationBackupLocation(p, prep.BackupID)
					if !ok {
						return errors.New("invalid journal path")
					}
					journaled = filepath.Join(parent, leaf)
					old, err := os.ReadFile(journaled)
					if err != nil {
						return err
					}
					if string(old) != string(initial) {
						return errors.New("journal did not carry original preimage")
					}
					if m.perturb == "remove" || m.perturb == "edit" {
						if m.perturb == "remove" {
							return os.Remove(journaled)
						}
						old[0] ^= 1
						return os.WriteFile(journaled, old, 0600)
					}
					return nil
				},
			})
			if m.perturb != "" {
				wantFailure := ManagedRegistrationFailureBackupReferenceInvalid
				if m.perturb == "cancel" {
					wantFailure = ManagedRegistrationFailureBackup
				}
				if result.Invoked || journaled == "" || result.Phase != ManagedRegistrationPhaseBackup || result.Failure != wantFailure {
					t.Fatalf("managed mutation did not refuse missing journaled backup: %+v", result)
				}
				current, err := os.ReadFile(p)
				if err != nil || string(current) != string(initial) {
					t.Fatalf("refusal changed the live config: %v", err)
				}
				if _, err := os.Stat(older); err != nil {
					t.Fatalf("refusal pruned an older backup: %v", err)
				}
				return
			}
			if !result.Invoked || journaled == "" || result.Settlement != ManagedRegistrationSettlementVerified {
				t.Fatalf("test did not reach intended boundary: %+v", result)
			}
			entry, err := l.GetEntry(desired.Name)
			if err != nil || entry == nil || entry.URL != desired.URL || entry.ToolTimeoutSec != 15 {
				t.Fatalf("managed desired value did not settle: %v %v", entry, err)
			}
			if _, err := os.Stat(older); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("older eligible backup was not rotated: %v", err)
			}
			got, err := os.ReadFile(journaled)
			if err != nil || string(got) != string(initial) {
				t.Fatalf("journaled preimage does not survive managed retention: %v", err)
			}
		})
	}
}

type auditRecoveryExistingBackupOnly struct{ auditManagedBackupDisk }

func (auditRecoveryExistingBackupOnly) Create(context.Context, string, string, []byte, string) (ManagedRegistrationBackupCreateReceipt, error) {
	return ManagedRegistrationBackupCreateReceipt{}, errors.New("exact recovery attempted to create a second backup")
}

func TestAuditManagedRecoveryPreservesPreparedBackupID(t *testing.T) {
	for _, mode := range []string{"exact-existing-backup", "changed-prepared-backup"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			live := filepath.Join(dir, "config.toml")
			initial := []byte("# original preimage\n[mcp_servers.sibling]\nurl = \"http://127.0.0.1:47511/mcp\"\n")
			prepared := live + backupSuffixPrefix + "20000101-020101"
			older := live + backupSuffixPrefix + "20000101-010101"
			retained := initial
			if mode == "changed-prepared-backup" {
				retained = append([]byte(nil), initial...)
				retained[0] ^= 1
			}
			for p, b := range map[string][]byte{live: initial, prepared: retained, older: []byte("previous ordinary backup")} {
				if err := os.WriteFile(p, b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			future := time.Now().Add(24 * time.Hour)
			if err := os.Chtimes(older, future, future); err != nil {
				t.Fatal(err)
			}
			id, err := ParseManagedRegistrationBackupID(filepath.Base(prepared))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			l := newLockingClient(&codexCLI{path: live})
			managed := requireW10ManagedRegistrationClient(t, l)
			before, err := managed.SnapshotManagedRegistration(ctx, "recovered_fixture")
			if err != nil || before.Exists {
				t.Fatalf("fixture baseline is not absent: %+v %v", before, err)
			}
			desired := MCPEntry{Name: "recovered_fixture", URL: "http://127.0.0.1:47512/mcp", ToolTimeoutSec: 15}
			target, err := ManagedRegistrationTargetFingerprint(desired, false)
			if err != nil {
				t.Fatal(err)
			}
			observedReceipt := false
			result := managed.ConditionalManagedRegistrationExactCreate(ctx, ManagedRegistrationMutationRequest{
				EntryName: desired.Name, ExpectedConfigSHA256: before.ConfigSHA256, ExpectedEntrySHA256: before.EntrySHA256, ExpectedConfigPathSHA256: before.ConfigPathSHA256, ExpectedEntryKeySHA256: before.EntryKeySHA256, ExpectedBaseline: before, ExpectedTargetSHA256: target, PreparedBackupID: id, Desired: desired, BackupKeepN: 1, BackupIO: auditRecoveryExistingBackupOnly{},
				BeforeWrite: func(p ManagedRegistrationMutationPreparation) error {
					if p.BackupID != id {
						return errors.New("exact recovery changed prepared backup identity")
					}
					observedReceipt = true
					return nil
				},
			})
			if mode == "changed-prepared-backup" {
				if observedReceipt || result.Invoked || result.Failure != ManagedRegistrationFailureBackupReferenceInvalid {
					t.Fatalf("changed receipt not refused: %+v", result)
				}
				b, err := os.ReadFile(live)
				if err != nil || string(b) != string(initial) {
					t.Fatalf("refusal modified live config: %v", err)
				}
				if _, err := os.Stat(older); err != nil {
					t.Fatalf("refusal pruned prior backup: %v", err)
				}
			} else {
				if !observedReceipt || !result.Invoked || result.Settlement != ManagedRegistrationSettlementVerified {
					t.Fatalf("exact retry did not settle: %+v", result)
				}
				entry, err := l.GetEntry(desired.Name)
				if err != nil || entry == nil || entry.URL != desired.URL {
					t.Fatalf("verified readback missing: %+v %v", entry, err)
				}
				paths, err := filepath.Glob(live + backupSuffixPrefix + "*")
				if err != nil || len(paths) != 1 || paths[0] != prepared {
					t.Fatalf("expected one prepared backup and no new file: %v %v", paths, err)
				}
			}
			got, err := os.ReadFile(prepared)
			if err != nil || string(got) != string(retained) {
				t.Fatalf("prepared file was overwritten or lost: %v", err)
			}
		})
	}
}
