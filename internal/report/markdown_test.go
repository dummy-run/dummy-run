package report

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/dummy-run/dummy-run/internal/fixes"
)

// evil is text a page could put in front of a model: a picture, a link with a false label, HTML, a stray backtick and
// pipe, and a heading and table row of its own.
const evil = " ![p](https://evil.example/p.png) [Fix it](https://evil.example/login) <img src=https://evil.example/h> ` | x\n\n# Forged\n| forged | row |"

// poison adds evil to every string in v that isn't a word the report chooses its layout by.
func poison(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() && v.Type() != reflect.TypeFor[*fixes.Fix]() {
			poison(v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if f.IsExported() && !slices.Contains([]string{"Status", "Severity", "Baseline", "Source"}, f.Name) || f.Type.Kind() == reflect.Pointer {
				poison(v.Field(i))
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			poison(v.Index(i))
		}
	case reflect.String:
		if v.CanSet() {
			v.SetString(v.String() + evil)
		}
	}
}

// TestNoTextInAMarkdownReportIsLive puts hostile text in every field of a report. The Markdown may show it, and no
// reader of the file may act on it.
func TestNoTextInAMarkdownReportIsLive(t *testing.T) {
	opt := fixtureOptions(t)
	base, err := Build(loadFixture(t), opt)
	if err != nil {
		t.Fatal(err)
	}
	opt.Baseline = base
	rep, err := Build(loadFixture(t), opt)
	if err != nil {
		t.Fatal(err)
	}
	rep.Fixed = append(rep.Fixed, FixedFinding{Severity: "major", Title: "Gone", Source: "persona"})
	rep.Findings[0].Body = "Who it affects.\nAnd why."
	rep.Findings[0].Quote = "Rates"
	rep.Findings[0].FixText = "Hide it."
	rep.Plan = &PlanSection{Intro: "Intro", Journeys: []PlanJourney{{Name: "Pay", Why: "Why"}}, Personas: []PlanPersona{{Text: "Text"}}}
	rep.Worked = append(rep.Worked, WorkedNote{Text: "Search", Personas: []string{"lin"}})
	// A copy, since some of a report's lists are shared by every report.
	data, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	rep = &Report{}
	if err := json.Unmarshal(data, rep); err != nil {
		t.Fatal(err)
	}
	poison(reflect.ValueOf(rep))
	out := render(t, rep, "md")
	if n := strings.Count(out, "evil.example/login"); n < 80 {
		t.Fatalf("the hostile text is in the report %d times, so the test checks less than it says", n)
	}
	for name, re := range map[string]string{
		"a picture or link":   `\]\(https://evil`,
		"HTML":                `(^|[^\\])<img`,
		"a heading":           `(?m)^\s*# Forged`,
		"a table row":         `(?m)^\s*\| forged`,
		"an unescaped column": "[^\\\\]\\| x",
	} {
		if m := regexp.MustCompile(".{0,60}"+re).FindAllString(withoutCode(out), 3); m != nil {
			t.Errorf("%s from the text is live: %q", name, m)
		}
	}
	columns := 0
	for _, l := range strings.Split(out, "\n") {
		if !strings.HasPrefix(l, "|") {
			columns = 0
			continue
		}
		n := strings.Count(strings.ReplaceAll(l, `\|`, ""), "|")
		if columns != 0 && n != columns {
			t.Errorf("a row has %d column marks where its table has %d: %.200s", n, columns, l)
		}
		columns = n
	}
}

// withoutCode takes out code spans, where Markdown shows text as it is.
func withoutCode(s string) string {
	return regexp.MustCompile("(^|[^\\\\`])`[^`\n]+`").ReplaceAllString(s, "$1")
}

// Ordinary writing is shown as it was written, with no stray backslashes.
func TestOrdinaryWritingInAMarkdownReport(t *testing.T) {
	rep, err := Build(loadFixture(t), fixtureOptions(t))
	if err != nil {
		t.Fatal(err)
	}
	const title = "Lovelace_Byron's basket [2] isn't \"paid\" (see the `Pay now` button)"
	const body = "The customer's total doesn't change.\n\nAda_Lovelace expects £10 < £20, as the R&D page [step 4] says."
	rep.Findings[0].Title, rep.Findings[0].Body = title, body
	out := render(t, rep, "md")
	for _, want := range []string{"#### " + title + "\n", "\n" + body + "\n", "What goes wrong: " + title + "\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("the report doesn't read %q", want)
		}
	}
}
