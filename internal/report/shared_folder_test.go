package report

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dummy-run/dummy-run/internal/record"
)

// png1 is a one pixel PNG.
const png1 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="

func onePixel(t *testing.T) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(png1)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func shotHit(dir string, paths ...string) hit {
	rec := &record.Record{ID: "r1"}
	f := record.Finding{}
	for i, p := range paths {
		rec.Steps = append(rec.Steps, record.Step{N: i + 1, Screenshot: p})
		f.Steps = append(f.Steps, i+1)
	}
	return hit{run: &Run{Dir: dir, Rec: rec}, f: f}
}

// A run folder can come from someone else, so a screenshot in it that is a link never brings another file into the
// report, whether it is found beside the record or in the run's own folder.
func TestALinkedScreenshotIsLeftOutOfTheReport(t *testing.T) {
	root := t.TempDir()
	run := filepath.Join(root, "run")
	if err := os.MkdirAll(filepath.Join(run, "r1", "screens"), 0o750); err != nil {
		t.Fatal(err)
	}
	// A real picture, so only the link itself can be what refuses it.
	outside := filepath.Join(root, "private.png")
	if err := os.WriteFile(outside, onePixel(t), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"linked.png", "r1/screens/001.png"} {
		if err := os.Symlink(outside, filepath.Join(run, filepath.FromSlash(name))); err != nil {
			t.Skip("no symbolic links here: ", err)
		}
	}
	if err := os.Symlink(root, filepath.Join(run, "up")); err != nil {
		t.Skip("no symbolic links here: ", err)
	}
	for _, s := range screenshotsFor(shotHit(run, "linked.png", "screens/001.png", "up/private.png")) {
		if s.File != "" || embedShot(s) != "" {
			t.Errorf("%s: found at %q, want it left out", s.Path, s.File)
		}
	}
}

// Only a picture is embedded, whatever the file is called.
func TestOnlyPicturesAreEmbedded(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string][]byte{"real.png": onePixel(t), "text.png": []byte("just some words"), "page.png": []byte("<svg xmlns='http://www.w3.org/2000/svg'/>")} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	shots := screenshotsFor(shotHit(dir, "real.png", "text.png", "page.png"))
	if got := string(embedShot(shots[0])); got != "data:image/png;base64,"+png1 {
		t.Errorf("the picture embeds as %q", got)
	}
	for _, s := range shots[1:] {
		if got := embedShot(s); got != "" {
			t.Errorf("%s isn't a picture but embeds as %q", s.Path, got)
		}
	}
}

// The whole path from a record to the HTML: the report builds, names the missing picture and holds nothing of the
// file the link points at.
func TestAReportHoldsNothingFromOutsideTheRunFolder(t *testing.T) {
	dir := t.TempDir()
	data, err := os.ReadFile("../../examples/runs/2026-10-16-ada-editor-003.json")
	if err != nil {
		t.Fatal(err)
	}
	const id = "2026-10-16-ada-editor-003"
	text := strings.Replace(string(data), `"n": 7,`, `"n": 7, "screenshot": "`+id+`/screens/007.png",`, 1)
	if text == string(data) {
		t.Fatal("the example record has no step 7 to change")
	}
	runs := filepath.Join(dir, "runs")
	if err := os.MkdirAll(filepath.Join(runs, id, "screens"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runs, id+".json"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dir, "private.txt")
	if err := os.WriteFile(outside, []byte("private words"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(runs, id, "screens", "007.png")); err != nil {
		t.Skip("no symbolic links here: ", err)
	}
	loaded, err := LoadRuns(runs)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := Build(loaded, Options{Date: fixedDate})
	if err != nil {
		t.Fatal(err)
	}
	out := render(t, rep, "html")
	if strings.Contains(out, base64.StdEncoding.EncodeToString([]byte("private words"))) {
		t.Error("the report holds the file the link points at")
	}
	if !strings.Contains(out, "The screenshot for this finding was not found") {
		t.Error("the report doesn't say the screenshot is missing")
	}
}
