//go:build unix

package config

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func mkfifo(t *testing.T) string {
	t.Helper()
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	return fifo
}

func TestLoadRejectsFIFO(t *testing.T) {
	// Opening a FIFO without a writer would block: Load must not wait.
	if err := Load(t.Context(), mkfifo(t), &testConfig{}); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("Load(fifo) = %v", err)
	}
}

func TestOpenRegularDoesNotBlockOnFIFO(t *testing.T) {
	// openRegular is what readFile calls, so this is the case of a path
	// replaced by a FIFO after any check of the path itself.
	fifo := mkfifo(t)
	done := make(chan error, 1)
	go func() {
		f, err := openRegular(fifo)
		if err == nil {
			f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("openRegular(fifo) = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("openRegular(fifo) blocked")
	}
}
