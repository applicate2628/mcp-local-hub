package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	manifestCreateStagePrefix = ".manifest-create-"
	manifestCreateStageSuffix = ".tmp"
	// This is the historical token width of the producer's on-disk namespace.
	manifestCreateStageRandomBytes = 16
	manifestCreateStageTokenLength = (8*manifestCreateStageRandomBytes + 4) / 5
)

func newManifestCreateStageName() string {
	var random [manifestCreateStageRandomBytes]byte
	rand.Read(random[:])
	token := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(random[:])
	return manifestCreateStagePrefix + token + manifestCreateStageSuffix
}

func isManifestCreateStageName(name string) bool {
	token, prefixed := strings.CutPrefix(name, manifestCreateStagePrefix)
	token, suffixed := strings.CutSuffix(token, manifestCreateStageSuffix)
	if !prefixed || !suffixed || len(token) != manifestCreateStageTokenLength {
		return false
	}
	for _, c := range token {
		if (c < 'A' || c > 'Z') && (c < '2' || c > '7') {
			return false
		}
	}
	return true
}

func manifestNameExists(target string) error {
	return fmt.Errorf("manifest %q already exists at %s; use edit instead: %w", filepath.Base(filepath.Dir(target)), target, ErrManifestNameExists)
}

// The final name is the publication boundary. Only a fully written, synced
// and closed sibling may cross it, without replacing a concurrent winner.
type manifestCreateStorage struct {
	write   func(*os.File, []byte) (int, error)
	publish func(source, target string) (sourceConsumed bool, err error)
	remove  func(string) error
}

func (s manifestCreateStorage) create(target string, raw []byte) (resultErr error) {
	temp := filepath.Join(filepath.Dir(target), newManifestCreateStageName())
	file, err := os.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("create manifest temporary file: %w", err)
	}
	var published, sourceConsumed bool
	defer func() {
		if sourceConsumed {
			return
		}
		if err := s.remove(temp); err != nil && !errors.Is(err, os.ErrNotExist) {
			resultErr = errors.Join(resultErr, fmt.Errorf("remove manifest temporary file: %w", err))
			if published {
				resultErr = &ManifestCreatedError{Cause: resultErr}
			}
		}
	}()
	if err := s.stage(file, raw); err != nil {
		return err
	}
	sourceConsumed, err = s.publish(temp, target)
	if errors.Is(err, os.ErrExist) {
		return manifestNameExists(target)
	}
	if err != nil {
		return fmt.Errorf("publish manifest: %w", err)
	}
	published = true
	return nil
}

func (s manifestCreateStorage) stage(file *os.File, raw []byte) error {
	written, writeErr := s.write(file, raw)
	if writeErr == nil && written != len(raw) {
		writeErr = io.ErrShortWrite
	}
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return fmt.Errorf("stage manifest: %w", err)
	}
	return nil
}

func manifestCreateSlotCensus(ctx context.Context, slot manifestCreateSlot) ([]manifestCreateSlotEntry, error) {
	if err := slot.VerifyBinding(ctx); err != nil {
		return nil, err
	}
	entries, err := slot.Census(ctx)
	if err != nil {
		return nil, err
	}
	entries = slices.Clone(entries)
	slices.SortFunc(entries, func(a, b manifestCreateSlotEntry) int {
		return strings.Compare(a.Name, b.Name)
	})
	if err := slot.VerifyBinding(ctx); err != nil {
		return nil, err
	}
	return entries, nil
}

func verifyManifestCreateSlotCensus(ctx context.Context, slot manifestCreateSlot, expected []manifestCreateSlotEntry) error {
	actual, err := manifestCreateSlotCensus(ctx, slot)
	if err != nil {
		return err
	}
	if !slices.Equal(actual, expected) {
		return errors.New("PROJECT_SERVICE_PENDING_MANIFEST_SLOT_CHANGED")
	}
	return nil
}

func appendManifestCreateSlotCensus(previous []manifestCreateSlotEntry, entry manifestCreateSlotEntry) []manifestCreateSlotEntry {
	entry.SHA256 = ""
	entries := slices.Concat(previous, []manifestCreateSlotEntry{entry})
	slices.SortFunc(entries, func(a, b manifestCreateSlotEntry) int {
		return strings.Compare(a.Name, b.Name)
	})
	return entries
}

func (s manifestCreateStorage) createInBoundSlot(ctx context.Context, slot manifestCreateSlot, previous []manifestCreateSlotEntry, target string, raw []byte) (resultErr error) {
	name := newManifestCreateStageName()
	file, identity, err := slot.CreateStage(ctx, name)
	if err != nil {
		return fmt.Errorf("create manifest temporary file: %w", err)
	}
	needsRemoval, published := true, false
	removeOwnedStage := func() error {
		needsRemoval = false
		cleanupCtx := context.WithoutCancel(ctx)
		err := slot.RemoveOwnedStage(cleanupCtx, name, identity)
		if errors.Is(err, os.ErrNotExist) {
			err = slot.VerifyBinding(cleanupCtx)
		}
		if err != nil {
			return fmt.Errorf("remove manifest temporary file: %w", err)
		}
		return nil
	}
	defer func() {
		if needsRemoval {
			resultErr = errors.Join(resultErr, removeOwnedStage())
		}
		var committed *ManifestCreatedError
		if published && resultErr != nil && !errors.As(resultErr, &committed) {
			resultErr = &ManifestCreatedError{Cause: resultErr}
		}
	}()
	if err := s.stage(file, raw); err != nil {
		return err
	}
	staged := manifestCreateSlotEntry{Name: name, Identity: identity, SHA256: ManifestHashContent(raw), Size: int64(len(raw))}
	if err := verifyManifestCreateSlotCensus(ctx, slot, appendManifestCreateSlotCensus(previous, staged)); err != nil {
		return err
	}
	final := filepath.Base(target)
	sourceConsumed, err := slot.PublishStageNoReplace(ctx, staged, final)
	published = sourceConsumed
	needsRemoval = !sourceConsumed
	if errors.Is(err, os.ErrExist) {
		return manifestNameExists(target)
	}
	if err != nil {
		return fmt.Errorf("publish manifest: %w", err)
	}
	published = true
	if needsRemoval {
		if err := removeOwnedStage(); err != nil {
			return err
		}
	}
	readback, received, err := slot.ReadManifest(ctx, final)
	if err != nil {
		return fmt.Errorf("verify published manifest: %w", err)
	}
	staged.Name = final
	if received != staged || !bytes.Equal(readback, raw) {
		return errors.New("PROJECT_SERVICE_MANIFEST_READBACK_CHANGED")
	}
	return verifyManifestCreateSlotCensus(ctx, slot, appendManifestCreateSlotCensus(previous, staged))
}
