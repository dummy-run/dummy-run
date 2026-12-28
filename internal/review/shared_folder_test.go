package review

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dummy-run/dummy-run/internal/safefile"
)

// link makes a symbolic link, and skips the test where the system doesn't allow one.
func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Skip("no symbolic links here: ", err)
	}
}

// A run folder can come from someone else. A review log in it that is really a link must not send the reviewer's
// line to another file, and nothing in the folder changes when the decision is refused.
func TestADecisionNeverWritesThroughALinkedLog(t *testing.T) {
	for _, verdict := range []Decision{
		{Verdict: Confirmed, Reviewer: "R", At: when},
		{Verdict: Rejected, Reason: "noise", Reviewer: "R", At: when},
	} {
		dir := copyExamples(t)
		outside := filepath.Join(t.TempDir(), "settings")
		if err := os.WriteFile(outside, []byte("mine\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		link(t, outside, filepath.Join(dir, LogName))
		s := load(t, dir)
		g, _ := s.Find(fpShared)
		before := map[string][]byte{}
		for _, o := range g.Occurrences {
			before[o.Path] = readFile(t, o.Path)
		}
		applied, err := Apply(g, verdict)
		if !errors.Is(err, safefile.ErrNotRegular) || len(applied) != 0 {
			t.Errorf("%s: applied %d, error %v, want a refusal", verdict.Verdict, len(applied), err)
		}
		if got := readFile(t, outside); string(got) != "mine\n" {
			t.Errorf("%s: the file outside the folder now holds %q", verdict.Verdict, got)
		}
		for p, want := range before {
			if !bytes.Equal(readFile(t, p), want) {
				t.Errorf("%s: %s changed although the decision was refused", verdict.Verdict, filepath.Base(p))
			}
		}
	}
}

// A link that stays inside the folder is refused too, and so is one that points at nothing yet.
func TestALinkedLogIsRefusedWhereverItPoints(t *testing.T) {
	for name, target := range map[string]string{"another file in the folder": "notes.txt", "a file that doesn't exist": "missing.txt"} {
		dir := copyExamples(t)
		notes := filepath.Join(dir, "notes.txt")
		if err := os.WriteFile(notes, []byte("mine\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		link(t, target, filepath.Join(dir, LogName))
		g, _ := load(t, dir).Find(fpLone)
		if _, err := Apply(g, Decision{Verdict: Confirmed, Reviewer: "R", At: when}); !errors.Is(err, safefile.ErrNotRegular) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
		if got := readFile(t, notes); string(got) != "mine\n" {
			t.Errorf("%s: notes.txt now holds %q", name, got)
		}
		if _, err := os.Stat(filepath.Join(dir, "missing.txt")); err == nil {
			t.Errorf("%s: the link's target was created", name)
		}
	}
}

// The step details shown to the reviewer come from the run folder and nowhere else.
func TestStepDetailsComeOnlyFromTheRunFolder(t *testing.T) {
	const run = "2026-10-16-lin-contributor-004"
	steps := `{"step":9,"page":{"focus":{"role":"button","name":"From elsewhere"}}}` + "\n"
	dir := copyExamples(t)
	outside := filepath.Join(t.TempDir(), "steps.jsonl")
	if err := os.WriteFile(outside, []byte(steps), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, run, "screens"), 0o750); err != nil {
		t.Fatal(err)
	}
	link(t, outside, filepath.Join(dir, run, "steps.jsonl"))
	link(t, outside, filepath.Join(dir, run, "screens", "009.png"))
	g, _ := load(t, dir).Find(fpShared)
	var out bytes.Buffer
	Render(&out, g)
	if strings.Contains(out.String(), "From elsewhere") {
		t.Errorf("a linked steps.jsonl was read:\n%s", out.String())
	}
	if strings.Contains(out.String(), "009.png\n") {
		t.Errorf("the reviewer is sent to a linked screenshot:\n%s", out.String())
	}
}
