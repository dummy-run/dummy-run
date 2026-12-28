package coverage

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

const evil = " ![p](https://evil.example/p.png) [Fix it](https://evil.example/login) <img src=https://evil.example/h> ` | x\n\n# Forged\n| forged | row |"

func poison(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			poison(v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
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

// A coverage report names problems, routes and personas from run records. The Markdown may show the text, and no
// reader of the file may act on it.
func TestNoTextInACoverageReportIsLive(t *testing.T) {
	rep := build(t, world("abc1234", []string{"A", "B"}, []string{"A"}, []string{"C"}), opts())
	data, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	rep = &Report{}
	if err := json.Unmarshal(data, rep); err != nil {
		t.Fatal(err)
	}
	band := "high"
	for i := range rep.Findings {
		rep.Findings[i].Band = &band
	}
	rep.Reach.Dimensions["viewport"+evil] = DimensionUse{Used: 1, Values: []string{"phone" + evil}}
	poison(reflect.ValueOf(rep))
	out := regexp.MustCompile("(^|[^\\\\`])`[^`\n]+`").ReplaceAllString(rep.Markdown(), "$1")
	if n := strings.Count(out, "evil.example/login"); n < 10 {
		t.Fatalf("the hostile text is in the report %d times, so the test checks less than it says", n)
	}
	for name, re := range map[string]string{
		"a picture or link": `\]\(https://evil`, "HTML": `(^|[^\\])<img`, "a heading": `(?m)^\s*# Forged`, "a table row": `(?m)^\s*\| forged`,
		"an unescaped column": "[^\\\\]\\| x",
	} {
		if m := regexp.MustCompile(".{0,60}"+re).FindAllString(out, 3); m != nil {
			t.Errorf("%s from the text is live: %q", name, m)
		}
	}
}

func TestOrdinaryWritingInACoverageReport(t *testing.T) {
	rep := build(t, world("abc1234", []string{"A", "B"}, []string{"A"}, []string{"C"}), opts())
	const title = "Lovelace_Byron's basket [2] isn't \"paid\""
	rep.Findings[0].Title = title
	if out := rep.Markdown(); !strings.Contains(out, "): "+title+". ") {
		t.Errorf("the title doesn't read as it was written:\n%s", out)
	}
}
