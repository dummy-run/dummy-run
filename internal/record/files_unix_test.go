//go:build unix

package record

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A pipe among the records is left out, like a folder. Reading it would wait for a writer that never comes.
func TestFilesLeavesOutAPipe(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "a.json"), 0o600); err != nil {
		t.Skip("no pipes here: ", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Files(dir)
	if err != nil || len(got) != 1 || filepath.Base(got[0]) != "b.json" {
		t.Errorf("%v, %v", got, err)
	}
}
