//go:build unix

package config

import (
	"os"
	"syscall"
)

// openRegular opens the regular file at path for reading. It opens without
// blocking, so a FIFO, even one that replaced the file a moment ago, is
// rejected instead of waiting for a writer. Reads from regular files never
// block, so the flag makes no difference to them.
func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return checkRegular(f, path)
}
