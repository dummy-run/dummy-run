// Package termtext makes text safe to print on a terminal. A page, a model or a run record from someone else can put
// anything in the text Dummy Run prints, including control characters that move the cursor, rewrite earlier lines, set
// the clipboard or change the window's title. A line break is enough to print a line that looks like Dummy Run's own.
//
// Print such text through Fprintf and Fprintln, which clean every argument and leave the format alone.
package termtext

import (
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode"
)

// errorIndent starts each line of an error after its first, so none of them can pass for a line of its own.
const errorIndent = "\n    "

// Line returns s as one line: each control character, line break and tab becomes a space, and characters that turn
// the direction of the text around are dropped. All other text is unchanged, in any script.
func Line(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r), r == '\u2028', r == '\u2029':
			return ' '
		case r >= '\u202a' && r <= '\u202e', r >= '\u2066' && r <= '\u2069':
			return -1
		}
		return r
	}, s)
}

// Fprintf is fmt.Fprintf with each argument made safe: a string becomes one line, and an error keeps its line breaks
// with the later lines indented.
func Fprintf(w io.Writer, format string, args ...any) {
	if false {
		_ = fmt.Sprintf(format, args...) // makes go vet check the calls of Fprintf as it checks fmt's
	}
	_, _ = fmt.Fprintf(w, format, clean(args)...)
}

// Fprintln is fmt.Fprintln with each argument made safe, as in Fprintf.
func Fprintln(w io.Writer, args ...any) {
	_, _ = fmt.Fprintln(w, clean(args)...)
}

func clean(args []any) []any {
	out := make([]any, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case error:
			lines := strings.Split(v.Error(), "\n")
			for j := range lines {
				lines[j] = Line(strings.TrimSuffix(lines[j], "\r"))
			}
			out[i] = strings.Join(lines, errorIndent)
		case fmt.Stringer:
			out[i] = Line(v.String())
		default:
			switch rv := reflect.ValueOf(a); rv.Kind() {
			case reflect.String:
				out[i] = Line(rv.String())
			case reflect.Slice, reflect.Array, reflect.Map, reflect.Struct, reflect.Pointer, reflect.Interface:
				out[i] = Line(fmt.Sprint(a))
			default:
				out[i] = a
			}
		}
	}
	return out
}
