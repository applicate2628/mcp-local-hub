//go:build !windows

package clients

import (
	"os"
	"syscall"
)

func openCodexHomeReferent(path string) (*os.File, error) {
	// A link to a FIFO must not block before we can inspect its type.
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

func statCodexHomeReferent(file *os.File) (os.FileInfo, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrProjectClientInvalid
	}
	return info, nil
}
