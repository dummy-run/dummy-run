package termtext

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// hostile holds an escape sequence, a one-character C1 introducer, a bell, a backspace, a carriage return, a line
// separator, an override that turns text around, a byte that isn't UTF-8 and plain line breaks.
const hostile = "a\x1b]0;t\x07b\u009b2Jc\bd\re\u2028f\u202eg\x9bh\u0085i\x7fj\nk\tl"

func unsafe(s string) bool {
	return !utf8.ValidString(s) || strings.ContainsFunc(s, unicode.IsControl) || strings.ContainsAny(s, "\u2028\u2029\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069")
}

func TestHostileTextBecomesOneSafeLine(t *testing.T) {
	got := Line(hostile)
	if unsafe(got) {
		t.Errorf("control characters survive: %q", got)
	}
	for _, c := range "abcdefghijkl" {
		if !strings.ContainsRune(got, c) {
			t.Errorf("%c was lost from %q", c, got)
		}
	}
}

// Ordinary text in any script comes through as it was.
func TestOrdinaryTextIsUnchanged(t *testing.T) {
	for _, s := range []string{"", "Sarah's “Pay now” button [2] <main> a_b", "naïve café, 価格, цена, سعر, מחיר", "👩🏽‍💻 done", "C:\\Users\\a & b | c"} {
		if got := Line(s); got != s {
			t.Errorf("Line(%q) = %q", s, got)
		}
	}
}

type word string

type named struct{ text string }

func (n named) String() string { return n.text }

func TestPrintingCleansEveryKindOfArgument(t *testing.T) {
	var b bytes.Buffer
	Fprintf(&b, "%s|%v|%s|%v|%q|%d|%.1f|%v|\n", hostile, word(hostile), named{hostile}, []string{hostile}, "say \"hi\"", 7, 1.5, nil)
	Fprintln(&b, "dummyrun:", hostile)
	lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d lines, want 2: %q", len(lines), b.String())
	}
	for _, l := range lines {
		if unsafe(l) {
			t.Errorf("control characters survive: %q", l)
		}
	}
	if want := `|"say \"hi\""|7|1.5|<nil>|`; !strings.HasSuffix(lines[0], want) {
		t.Errorf("%q doesn't end in %q", lines[0], want)
	}
}

// An error can list several problems, so it keeps its lines, and none of them starts where Dummy Run's own do.
func TestAnErrorKeepsItsLines(t *testing.T) {
	var b bytes.Buffer
	Fprintln(&b, "dummyrun:", errors.New("two problems:\r\n- one \x1b[2J\n0 failing"))
	if got, want := b.String(), "dummyrun: two problems:\n    - one  [2J\n    0 failing\n"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

func TestAnyTextIsMadeSafe(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := string(rapid.SliceOf(rapid.Byte()).Draw(rt, "bytes")) + rapid.String().Draw(rt, "text")
		got := Line(s)
		if unsafe(got) {
			rt.Fatalf("Line(%q) = %q", s, got)
		}
		if again := Line(got); again != got {
			rt.Fatalf("a second pass changes %q to %q", got, again)
		}
	})
}
