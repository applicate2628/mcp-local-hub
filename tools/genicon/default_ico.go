package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// writeDefaultICO stages ordinary default outputs beside the destination.
// Until replacement, a failed stage write or close cannot modify the old ICO.
func writeDefaultICO(path string, data []byte, write func(string, []byte, os.FileMode) error) error {
	old, err := os.Lstat(path)
	switch {
	case err == nil:
		if !old.Mode().IsRegular() {
			return write(path, data, 0o644)
		}
		probe, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		if err := probe.Close(); err != nil {
			return err
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}

	dir, err := os.MkdirTemp(filepath.Dir(path), ".genicon-")
	if err != nil {
		return err
	}
	staged := filepath.Join(dir, "icon.ico")
	defer func() {
		for _, entry := range []string{staged, dir} {
			if err := os.Remove(entry); err != nil && !errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(os.Stderr, "genicon: temporary icon cleanup: %v\n", err)
			}
		}
	}()
	if err := write(staged, data, 0o644); err != nil {
		return err
	}
	if old != nil {
		if err := os.Chmod(staged, old.Mode().Perm()); err != nil {
			return err
		}
	}
	return os.Rename(staged, path)
}
