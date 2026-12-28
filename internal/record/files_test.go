package record

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFilesListsTheRecordsInAFolder(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"b.json", "a.json", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub.json"), 0o750); err != nil {
		t.Fatal(err)
	}
	got, err := Files(dir)
	if err != nil || len(got) != 2 || filepath.Base(got[0]) != "a.json" || filepath.Base(got[1]) != "b.json" {
		t.Errorf("%v, %v", got, err)
	}
	if got, err := Files(got[1]); err != nil || len(got) != 1 {
		t.Errorf("one file: %v, %v", got, err)
	}
	if _, err := Files(t.TempDir()); err == nil {
		t.Error("an empty folder gave no error")
	}
	if _, err := Files(filepath.Join(dir, "none")); !os.IsNotExist(err) {
		t.Errorf("a missing folder: %v", err)
	}
}
