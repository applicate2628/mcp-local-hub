package api

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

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
	temp := filepath.Join(filepath.Dir(target), ".manifest-create-"+rand.Text()+".tmp")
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
