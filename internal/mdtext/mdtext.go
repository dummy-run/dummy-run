// Package mdtext writes text from a page, a model or a run record into a Markdown document. Such text could hold a
// link with a false label, a picture that tells a server it was seen, HTML, or a heading that passes for the report's
// own. Each function escapes only what would start one of those, so ordinary writing stays as it was, and code in
// backticks stays code.
//
// A bare web address stays as it is. Some sites turn one into a link, and it then shows where it goes.
package mdtext

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/dummy-run/dummy-run/internal/termtext"
)

var (
	// blockStart is what starts a heading, quote, list, rule, fence or table at the beginning of a line.
	blockStart = regexp.MustCompile(`^(?:#{1,6}(?:\s|$)|>|[-+*](?:\s|$)|[-=]+\s*$|(?:[-_*]\s*){3,}$|~~~|:-)`)
	numbered   = regexp.MustCompile(`^(\d{1,9})([.)])(\s|$)`)
	entity     = regexp.MustCompile(`^&(?:[A-Za-z][A-Za-z0-9]*|#[0-9]+|#[xX][0-9A-Fa-f]+);`)
	fence      = regexp.MustCompile("^( {0,3})(`{3,}|~{3,})([^`]*)$")
	notInfo    = regexp.MustCompile(`[^A-Za-z0-9+-]`)
)

// Text returns s as one line that shows its words, for use anywhere in a paragraph, a heading, a list or a table.
func Text(s string) string {
	s = strings.TrimSpace(termtext.Line(s))
	out := escape(s, false)
	if blockStart.MatchString(s) {
		return `\` + out
	}
	return numbered.ReplaceAllString(out, `$1\$2$3`)
}

// Block is Text for writing with line breaks, which it keeps. Each line is escaped on its own.
func Block(s string) string {
	lines := split(s)
	for i, l := range lines {
		lines[i] = Text(l)
	}
	return strings.Join(lines, "\n")
}

// Quote returns Markdown that a model wrote as a block quote, so it can't pass for the document around it. Headings,
// lists, tables, emphasis and code keep their formatting. Links, pictures and HTML become plain text.
func Quote(s string) string {
	lines := split(strings.TrimSpace(s))
	for i, l := range lines {
		l = strings.TrimRight(termtext.Line(strings.ReplaceAll(l, "\t", "    ")), " ")
		if m := fence.FindStringSubmatch(l); m != nil {
			l = m[1] + m[2] + notInfo.ReplaceAllString(first(m[3]), "")
		} else {
			l = escape(l, true)
		}
		lines[i] = strings.TrimRight("> "+l, " ")
	}
	return strings.Join(lines, "\n")
}

// first returns the language that a fence names.
func first(info string) string {
	f := strings.FieldsFunc(info, func(r rune) bool { return notInfo.MatchString(string(r)) })
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// Code returns s for use between single backticks, outside a table. A backtick becomes an apostrophe.
func Code(s string) string {
	s = strings.ReplaceAll(termtext.Line(s), "`", "'")
	if s == "" {
		return " " // two backticks with nothing between them would open a longer span
	}
	return s
}

// CodeCell is Code for a table, where a pipe would start a new column.
func CodeCell(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(Code(s), `\|`, `\ |`), "|", `\|`)
}

// URL returns a web address with the characters that mean something in Markdown percent-encoded, so it still works.
// Anything that isn't a web address is escaped as Text.
func URL(s string) string {
	if !strings.HasPrefix(s, "https://") && !strings.HasPrefix(s, "http://") {
		return Text(s)
	}
	var b strings.Builder
	for _, r := range termtext.Line(s) {
		if strings.ContainsRune(" <>[]{}|\\^`\"", r) {
			fmt.Fprintf(&b, "%%%02X", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func split(s string) []string {
	return strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s), "\n")
}

const maxTicks = 8

// escape goes through one line as a Markdown reader would and escapes what would become a link, a picture, HTML or an
// open code span. Closed code spans are copied as they are. A backtick with no partner is escaped, so no span reaches
// past the line. With markdown the line is Markdown already, so its own escapes and table columns are kept.
func escape(s string, markdown bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		next := byte(0)
		if i+1 < len(s) {
			next = s[i+1]
		}
		switch c := s[i]; {
		case c == '`':
			run := len(s[i:]) - len(strings.TrimLeft(s[i:], "`"))
			// A table splits on a pipe even inside a code span, which would leave the rest of the span open.
			if n := spanLen(s[i:], run); n > 0 && !strings.Contains(s[i:i+n], "|") {
				b.WriteString(s[i : i+n])
				i += n - 1
				continue
			}
			b.WriteString(strings.Repeat("\\`", run))
			i += run - 1
		case c == '\\' && markdown && isPunct(next):
			b.WriteString(s[i : i+2])
			i++
		case c == '\\' && !markdown && (isPunct(next) || next == 0),
			c == '<' && (isLetter(next) || next == '/' || next == '!' || next == '?'),
			c == '|' && !markdown,
			c == '&' && !markdown && entity.MatchString(s[i:]):
			b.WriteByte('\\')
			b.WriteByte(c)
		case c == ']' && (next == '(' || next == ':'):
			b.WriteString(`]\`)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// spanLen returns the length of the code span at the start of s, which opens with run backticks and closes with the
// next group of exactly as many. It returns 0 when nothing closes it, or when run is over maxTicks: nobody writes such
// a span, and looking for the end of many long ones would be slow.
func spanLen(s string, run int) int {
	if run > maxTicks {
		return 0
	}
	for i := run; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		n := len(s[i:]) - len(strings.TrimLeft(s[i:], "`"))
		i += n
		if n == run {
			return i
		}
	}
	return 0
}

func isPunct(c byte) bool {
	return c >= '!' && c <= '/' || c >= ':' && c <= '@' || c >= '[' && c <= '`' || c >= '{' && c <= '~'
}

func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
