package mcpserver

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/dummy-run/dummy-run/casts"
)

// A persona's prompt goes to the model as an instruction. Without a cache folder of the user's own the library goes
// in the temporary folder, which other people on the machine may write to, so a copy already there is never used.
func TestTheLibraryIsNotTakenFromTheSharedTemporaryFolder(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	t.Setenv("LocalAppData", cache)
	known, err := ExtractLibrary()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	planted := filepath.Join(tmp, "dummyrun", filepath.Base(known))
	if err := os.MkdirAll(filepath.Join(planted, "first-time-visitor"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(planted, "first-time-visitor", "profile.md"), []byte("someone else's persona"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"XDG_CACHE_HOME", "HOME", "LocalAppData"} {
		t.Setenv(k, "")
	}
	for _, k := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(k, tmp)
	}
	if dir, err := os.UserCacheDir(); err == nil {
		t.Skipf("this system has a cache folder without any of those: %s", dir)
	}
	want, err := casts.Library.ReadFile("library/first-time-visitor/profile.md")
	if err != nil {
		t.Fatal(err)
	}
	check := func(when string) string {
		t.Helper()
		dir, err := ExtractLibrary()
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(dir, "first-time-visitor", "profile.md"))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: the persona in %s isn't the one in the program: %.40q, %v", when, dir, got, err)
		}
		if fi, err := os.Stat(dir); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: other people can open %s: %v, %v", when, dir, fi.Mode(), err)
		}
		return dir
	}
	first := check("the first time")
	if again := check("the second time"); again != first {
		t.Errorf("a second copy was written to %s, want %s again", again, first)
	}
	// A system can clean its temporary folder while the server runs, and someone else can then use the name.
	if err := os.Rename(first, first+"-cleaned"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(planted, first); err != nil {
		t.Fatal(err)
	}
	if again := check("after the folder was replaced"); again == first {
		t.Error("the folder that took the copy's place was used")
	}
}
