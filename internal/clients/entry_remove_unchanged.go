package clients

import (
	"bytes"
	"context"
	"errors"
	"reflect"
)

// RemoveUnchangedEntry removes only the entry accepted by owns. A missing
// entry is a no-op. An edited entry conflicts even when its URL still matches.
// The returned bool credits only a confirmed removal and lock release.
func RemoveUnchangedEntry(client Client, name string, receipt *ManagedRegistrationEntrySnapshot, owns func(*MCPEntry) bool) (bool, error) {
	l, ok := client.(*lockingClient)
	if !ok || l == nil || l.Client == nil || name == "" || owns == nil {
		return false, ErrEntryRemovalUnsupportedSource
	}
	if _, project := l.projectCodex(); project {
		return false, ErrEntryRemovalUnsupportedSource
	}
	// A projection can omit user fields. Bind the physical member before
	// checking ownership, so a replacement cannot supply its own evidence.
	var closeSnapshot func()
	var expected *MCPEntry
	req := ConditionalEntryMutationRequest{EntryName: name, Operation: EntryMutationRemove}
	_, err := withConfigLockExecutionContextMode(l.Client.ConfigPath(), context.Background(), func() error {
		data, err := l.readConfigBytesForLockedOperation()
		if err != nil {
			return err
		}
		expected, err = l.Client.GetEntry(name)
		if err != nil || expected == nil {
			return err
		}
		if receipt != nil {
			// Compare the member and its binding, not the file hash. An edit
			// to an unrelated sibling must not revoke the target receipt.
			raw, live, err := l.captureManagedRegistrationLocked(name)
			if err != nil {
				return err
			}
			if !bytes.Equal(raw.config, data) || !receipt.Exists || !live.Exists || live.ClientID != receipt.ClientID ||
				live.ConfigPathSHA256 != receipt.ConfigPathSHA256 || live.EntryKeySHA256 != receipt.EntryKeySHA256 ||
				live.EntrySHA256 != receipt.EntrySHA256 {
				return ErrEntryMutationPreconditionConflict
			}
		}
		if expected.RelayServer != "" || expected.RelayDaemon != "" {
			if err := verifyUninstallRelay(l.Client, data, expected); err != nil {
				return err
			}
		}
		if _, physical := l.Client.(physicalEntryTokenOwner); physical {
			source, err := l.resolveEntryRemovalSource(data, name)
			if err != nil {
				return err
			}
			defer source.release()
			req.RemovalSourceToken = source.fingerprint
			req.Context = context.Background()
			req.LockWaitTimeout = entryRemovalLockWait
		} else {
			// Legacy adapters lack a lossless member token. The entire file
			// must still be identical at the locked remove boundary.
			ancestors, _, release, err := removalAncestorIdentity(l.Client.ConfigPath())
			if err != nil {
				return err
			}
			defer release()
			req.removalSnapshot, closeSnapshot, err = l.captureConfigWriteSnapshot(context.Background(), data, ancestors)
			if err != nil {
				return err
			}
			req.BeforeMutation = func(EntryMutationPreparation) error {
				current, err := l.readConfigBytesForLockedOperation()
				if err != nil {
					return err
				}
				if !bytes.Equal(current, data) {
					return ErrEntryMutationPreconditionConflict
				}
				return nil
			}
		}
		return nil
	}, false)
	if closeSnapshot != nil {
		defer closeSnapshot()
	}
	if err != nil || expected == nil {
		return false, err
	}
	if !owns(expected) {
		return false, errors.New("entry is not hub-managed (neither relay tuple nor URL matches what this manifest would install)")
	}
	req.ExpectedLive = func(live *MCPEntry) bool { return reflect.DeepEqual(live, expected) }
	result := l.ConditionalEntryMutation(req)
	if result.PreconditionConflict && result.Before == nil {
		// A concurrent removal is idempotent. Release errors still matter.
		return false, result.ReleaseErr
	}
	err = errors.Join(result.PreparationErr, result.MutationErr, result.ObservationErr)
	if result.ReleaseErr != nil && !errors.Is(err, result.ReleaseErr) {
		err = errors.Join(err, result.ReleaseErr)
	}
	if err != nil {
		return false, err
	}
	if !result.Invoked || !result.ReleaseConfirmed || result.After != nil {
		return false, errors.New("entry removal could not be confirmed")
	}
	return true, nil
}

type entryRemovalWriter interface {
	removeEntryWithWriter(string, WriteConfigFileFunc) error
}

func (l *lockingClient) removeEntryWithSnapshot(name string, snapshot *ConfigWriteSnapshot) error {
	if snapshot == nil {
		return l.Client.RemoveEntry(name)
	}
	owner, ok := l.Client.(entryRemovalWriter)
	if !ok {
		return ErrEntryRemovalUnsupportedSource
	}
	return owner.removeEntryWithWriter(name, func(path string, data []byte) error {
		return writeConfigRequestWith(ConfigWriteRequest{
			Context: context.Background(), Path: path, Contents: data, ExpectedSnapshot: snapshot,
		})
	})
}

// The projection scans flags, so it cannot distinguish a different command,
// duplicate flags or a mixed --url/manifest invocation. Bind exactly the
// command shape emitted by AddEntry to the bytes protected by the mutation.
func verifyUninstallRelay(adapter Client, data []byte, expected *MCPEntry) error {
	member, present, err := uninstallRelayMember(adapter, data, expected.Name)
	if err != nil {
		return err
	}
	raw, _ := member.(map[string]any)
	want := []any{"relay", "--server", expected.RelayServer, "--daemon", expected.RelayDaemon}
	if !present || !isHubRelayShapeEntry(raw) || raw["command"] != expected.RelayExePath ||
		expected.RelayServer == "" || expected.RelayDaemon == "" || !reflect.DeepEqual(raw["args"], want) {
		return ErrEntryMutationPreconditionConflict
	}
	return nil
}

// Extract from the observed bytes only. The JSON adapters expose their
// physical section without needing registration or restore capabilities.
func uninstallRelayMember(adapter Client, data []byte, name string) (any, bool, error) {
	switch owner := adapter.(type) {
	case managedRegistrationEntryRawExtractor:
		return owner.EntryRawSubtree(data, name)
	case interface{ removalJSONSource() *jsonMCPClient }:
		return jsoncEntryRawSubtree(data, owner.removalJSONSource().sectionKey(), name)
	case *aider:
		cfg, err := owner.parseYAML(data)
		if err != nil {
			return nil, false, err
		}
		// GetEntry reads the first match but removal deletes all matches.
		// Only a unique item can authorize that operation.
		var selected map[string]any
		for _, item := range aiderServerList(cfg) {
			if aiderEntryName(item) != name {
				continue
			}
			if selected != nil {
				return nil, false, ErrEntryMutationPreconditionConflict
			}
			selected = asStringMap(item)
		}
		return selected, selected != nil, nil
	default:
		return nil, false, ErrEntryRemovalUnsupportedSource
	}
}
