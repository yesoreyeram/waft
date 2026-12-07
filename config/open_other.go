//go:build !unix

package config

import (
	"fmt"
	"os"
)

// openRegular opens the regular file at path for reading. It checks the
// path before opening it, as opening some special files blocks, and the
// open file afterwards, as the path may have been replaced in between.
func openRegular(path string) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return checkRegular(f, path)
}
