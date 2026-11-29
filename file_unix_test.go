//go:build unix

package config

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The open cannot block: a FIFO swapped in after the Stat fails at once
func TestOpenConfigNeverBlocks(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "config.toml")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Skip(err)
	}
	done := make(chan struct{})
	go func() {
		if f, err := openConfig(fifo); err == nil {
			f.Close()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("open blocked on a FIFO without a writer")
	}
}

// An owned file its group or every user can write is refused as another user's is
func TestOwnershipRefusesFilesOthersCanWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("value = 1\n"), 0600)
	c := New()
	mustNoError(t, c.Register("value", int64(0)))
	c.SetSecurityOptions(SecurityOptions{EnforceFileOwnership: true})
	for _, mode := range []os.FileMode{0o666, 0o664, 0o646} {
		mustNoError(t, os.Chmod(path, mode))
		if err := c.LoadFile(path); !errors.Is(err, ErrFileAccess) {
			t.Fatalf("loaded a file of mode %o: %v", mode, err)
		}
	}
	mustNoError(t, os.Chmod(path, 0o644))
	mustNoError(t, c.LoadFile(path))
}
