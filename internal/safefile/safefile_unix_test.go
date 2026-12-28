//go:build unix

package safefile

import (
	"errors"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A pipe in the folder is refused at once. Opening one the usual way waits for a writer that never comes.
func TestAPipeIsRefusedWithoutWaiting(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Skip("no pipes here: ", err)
	}
	done := make(chan error, 2)
	go func() {
		_, err := Read(dir, "pipe", 10)
		done <- err
		done <- Append(dir, "pipe", []byte("x"), 0o600)
	}()
	for range 2 {
		select {
		case err := <-done:
			if !errors.Is(err, ErrNotRegular) {
				t.Errorf("%v, want ErrNotRegular", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("still waiting on the pipe")
		}
	}
}
