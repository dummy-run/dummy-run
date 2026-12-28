package a11y

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dummy-run/dummy-run/internal/safefile"
)

// The folders a sweep compares with can come from a repository, so a link in one never brings another file's text
// into the results, and never sends what the sweep writes to another file.
func TestSweepFoldersAreNotLeftThroughALink(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "baselines")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outside, []byte("private\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"page.yaml", "shot.png"} {
		if err := os.Symlink(outside, filepath.Join(dir, name)); err != nil {
			t.Skip("no symbolic links here: ", err)
		}
	}
	if lines, found, err := earlierSnapshot(dir, "page.yaml"); !errors.Is(err, safefile.ErrNotRegular) || found || lines != nil {
		t.Errorf("a linked snapshot: %q, %v, %v", lines, found, err)
	}
	if lines, found, err := earlierSnapshot(dir, "none.yaml"); err != nil || found || lines != nil {
		t.Errorf("no snapshot yet: %q, %v, %v", lines, found, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "old.yaml"), []byte("- main:\n  - link\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if lines, found, err := earlierSnapshot(dir, "old.yaml"); err != nil || !found || len(lines) != 2 {
		t.Errorf("an earlier snapshot: %q, %v, %v", lines, found, err)
	}
	shot := filepath.Join(dir, "shot.png")
	if err := replaceFile(dir, shot, []byte("new picture")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(outside); string(got) != "private\n" {
		t.Errorf("the file outside the folder now holds %q", got)
	}
	if got, _ := os.ReadFile(shot); string(got) != "new picture" {
		t.Errorf("the screenshot holds %q", got)
	}
}
