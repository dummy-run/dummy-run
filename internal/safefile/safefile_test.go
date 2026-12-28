package safefile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Skip("no symbolic links here: ", err)
	}
}

func TestReadStaysInsideTheFolder(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "shared")
	write(t, filepath.Join(dir, "a", "ok.txt"), "fine")
	write(t, filepath.Join(root, "outside.txt"), "private")
	link(t, filepath.Join(root, "outside.txt"), filepath.Join(dir, "absolute"))
	link(t, "../outside.txt", filepath.Join(dir, "relative"))
	link(t, "a/ok.txt", filepath.Join(dir, "inside"))
	link(t, "..", filepath.Join(dir, "up"))
	if got, err := Read(dir, "a/ok.txt", 10); err != nil || string(got) != "fine" {
		t.Errorf("a plain file: %q, %v", got, err)
	}
	for _, name := range []string{"absolute", "relative", "inside", "a"} {
		if got, err := Read(dir, name, 100); !errors.Is(err, ErrNotRegular) || got != nil {
			t.Errorf("%s: %q, %v, want ErrNotRegular", name, got, err)
		}
		if err := Check(dir, name); !errors.Is(err, ErrNotRegular) {
			t.Errorf("Check(%s) = %v, want ErrNotRegular", name, err)
		}
	}
	for _, name := range []string{"../outside.txt", "up/outside.txt", filepath.Join(root, "outside.txt")} {
		if got, err := Read(dir, name, 100); err == nil {
			t.Errorf("%s: read %q from outside the folder", name, got)
		}
		if err := Check(dir, name); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Check(%s) = %v, want a refusal", name, err)
		}
	}
	if _, err := Read(dir, "none", 10); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file: %v, want ErrNotExist", err)
	}
	// The folder itself may be a link: the user named it.
	link(t, dir, filepath.Join(root, "alias"))
	if got, err := Read(filepath.Join(root, "alias"), "a/ok.txt", 10); err != nil || string(got) != "fine" {
		t.Errorf("through a linked folder: %q, %v", got, err)
	}
}

func TestReadHasALimit(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "f"), "12345")
	if got, err := Read(dir, "f", 5); err != nil || string(got) != "12345" {
		t.Errorf("at the limit: %q, %v", got, err)
	}
	if _, err := Read(dir, "f", 4); !errors.Is(err, ErrTooLarge) {
		t.Errorf("over the limit: %v, want ErrTooLarge", err)
	}
}

func TestAppendCreatesAndAddsButNeverFollowsALink(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "shared")
	write(t, filepath.Join(root, "outside.txt"), "private\n")
	write(t, filepath.Join(dir, "x"), "x")
	for range 2 {
		if err := Append(dir, "log", []byte("line\n"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := Read(dir, "log", 100); string(got) != "line\nline\n" {
		t.Errorf("the log holds %q", got)
	}
	link(t, "../outside.txt", filepath.Join(dir, "linked"))
	link(t, "nothing-here", filepath.Join(dir, "dangling"))
	for _, name := range []string{"linked", "dangling"} {
		if err := Append(dir, name, []byte("line\n"), 0o640); !errors.Is(err, ErrNotRegular) {
			t.Errorf("%s: %v, want ErrNotRegular", name, err)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(root, "outside.txt")); string(got) != "private\n" {
		t.Errorf("the file outside holds %q", got)
	}
	if _, err := os.Lstat(filepath.Join(dir, "nothing-here")); err == nil {
		t.Error("the dangling link's target was created")
	}
}

// Two people can start the same log at the same moment, and neither line is lost.
func TestAppendFromSeveralAtOnce(t *testing.T) {
	dir := t.TempDir()
	const n = 24
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			if err := Append(dir, "log", []byte("line\n"), 0o640); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	got, err := Read(dir, "log", 1000)
	if err != nil || strings.Count(string(got), "line\n") != n {
		t.Errorf("%d lines, want %d (%v)", strings.Count(string(got), "line\n"), n, err)
	}
}
