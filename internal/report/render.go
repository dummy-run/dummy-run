package report

import (
	"bytes"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	htmltemplate "html/template"
	"io"
	"net/http"
	"strings"
	texttemplate "text/template" // nosemgrep: go.lang.security.audit.xss.import-text-template.import-text-template -- the Markdown report is not HTML

	"github.com/dummy-run/dummy-run/internal/mdtext"
	"github.com/dummy-run/dummy-run/internal/safefile"
)

//go:embed templates/report.html.tmpl templates/report.md.tmpl
var templateFS embed.FS

// Formats lists the output formats.
var Formats = []string{"html", "md", "json", "sarif", "junit", "ctrf", "badge", "shields"}

// maxEmbedBytes is the largest screenshot embedded in HTML. A larger file is left out and named.
const maxEmbedBytes = 4 << 20

// Render writes the report in one format.
func Render(w io.Writer, rep *Report, format string) error {
	switch format {
	case "html":
		return renderHTML(w, rep)
	case "md":
		return renderMarkdown(w, rep)
	case "json":
		return renderJSON(w, rep)
	case "sarif":
		return renderSARIF(w, rep)
	case "badge":
		return RenderBadge(w, rep)
	case "shields":
		return RenderShields(w, rep)
	case "junit":
		return renderJUnit(w, rep)
	case "ctrf":
		return renderCTRF(w, rep)
	}
	return fmt.Errorf("unknown format %q: the formats are %s", format, strings.Join(Formats, ", "))
}

func renderJSON(w io.Writer, rep *Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

func cap1(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// codes writes each value as inline code separated by spaces, so a long list is not one comma-heavy sentence.
func codes(l []string) string {
	parts := make([]string, len(l))
	for i, s := range l {
		parts[i] = "`" + mdtext.Code(s) + "`"
	}
	return strings.Join(parts, " ")
}

func f1(p *float64) string {
	if p == nil {
		return "not estimable"
	}
	return fmt.Sprintf("%.1f", *p)
}

func f2(p *float64) string {
	if p == nil {
		return "not estimable"
	}
	return fmt.Sprintf("%.2f", *p)
}

func stepText(s StepRef) string {
	out := cap1(s.Action)
	if s.Target != "" {
		out += " " + s.Target
	}
	if s.Route != "" {
		out += " on " + s.Route
	} else if s.URL != "" {
		out += " at " + s.URL
	}
	return out + "."
}

func statusText(s string) string {
	if s == StatusConfirmed {
		return "Confirmed by a reviewer"
	}
	return "Not reviewed"
}

func baselineText(s string) string {
	switch s {
	case BaselineNew:
		return "New since the baseline"
	case BaselineStillPresent:
		return "Still present"
	case BaselineFixed:
		return "Fixed"
	}
	return s
}

func commonFuncs() map[string]any {
	return map[string]any{
		"cap":            cap1,
		"join":           func(l []string) string { return strings.Join(l, ", ") },
		"usd":            func(v float64) string { return fmt.Sprintf("$%.2f", v) },
		"f1":             f1,
		"f2":             f2,
		"stepText":       stepText,
		"statusText":     statusText,
		"confidenceText": confidenceText,
		"baselineText":   baselineText,
		"severities":     func() []string { return Severities },
		"sevGroups":      sevGroups,
		"segments":       segments,
		"longDate":       longDate,
		"period":         period,
		"howSure":        howSure,
		"impactSev":      impactSeverity,
		"plural":         plural,
		"pages":          pagesTested,
		"upper":          upperFirst,
		"inc":            func(i int) int { return i + 1 },
		"fixRules":       fixRules,
		"colourRules":    colourRules,
		"symptomText":    symptomText,
		"placeText":      placeText,
		"whoText":        whoText,
		"reproSteps":     reproSteps,
		"whereText":      whereText,
		"wcagText":       wcagText,
		"shotCaption":    shotCaption,
		"lookAt":         lookAt,
		"lead":           lead,
	}
}

func parseHTML() (*htmltemplate.Template, error) {
	funcs := htmltemplate.FuncMap(commonFuncs())
	funcs["shot"] = embedShot
	funcs["asset"] = asset
	return htmltemplate.New("report.html.tmpl").Funcs(funcs).ParseFS(templateFS, "templates/report.html.tmpl")
}

func renderHTML(w io.Writer, rep *Report) error {
	t, err := parseHTML()
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, rep); err != nil {
		return err
	}
	_, err = w.Write(buf.Bytes())
	return err
}

// imageTypes are the kinds of picture a report embeds, as http.DetectContentType names them from a file's first bytes.
var imageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// embedShot returns a data URI for a screenshot, or "" when the file is missing, too large or not a picture. The file
// is read only if it is a regular file inside the run folder.
func embedShot(s Screenshot) htmltemplate.URL {
	if s.File == "" {
		return ""
	}
	data, err := safefile.Read(s.dir, s.name, maxEmbedBytes)
	if err != nil {
		return ""
	}
	typ := http.DetectContentType(data)
	if !imageTypes[typ] {
		return ""
	}
	// The type comes from a fixed list and the rest is base64, so nothing in the URL is markup.
	// nosemgrep: go.lang.security.audit.xss.template-html-does-not-escape.unsafe-template-type, go.lang.security.audit.net.unescaped-data-in-url.unescaped-data-in-url
	return htmltemplate.URL("data:" + typ + ";base64," + base64.StdEncoding.EncodeToString(data)) //nolint:gosec // see above
}

// renderMarkdown writes the report as Markdown. A text template escapes nothing by itself, so every value in it that
// isn't a number goes through one of the functions below. TestNoTextInAMarkdownReportIsLive checks that.
func renderMarkdown(w io.Writer, rep *Report) error {
	funcs := texttemplate.FuncMap(commonFuncs())
	funcs["text"], funcs["para"], funcs["url"] = mdText, mdtext.Block, mdtext.URL
	funcs["code"], funcs["codecell"], funcs["codes"] = mdtext.Code, mdtext.CodeCell, codes
	t, err := texttemplate.New("report.md.tmpl").Funcs(funcs).ParseFS(templateFS, "templates/report.md.tmpl")
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, rep); err != nil {
		return err
	}
	_, err = w.Write(buf.Bytes())
	return err
}

// mdText is mdtext.Text for the template, which also prints numbers with it.
func mdText(v any) string { return mdtext.Text(fmt.Sprint(v)) }

// colourRules keeps the failed rules that have colour suggestions, in report order.
func colourRules(rules []AxeRule) []AxeRule {
	var out []AxeRule
	for _, r := range rules {
		if len(r.Colours) > 0 {
			out = append(out, r)
		}
	}
	return out
}

// fixRules keeps the failed rules the fix library has an entry for, in report order.
func fixRules(rules []AxeRule) []AxeRule {
	var out []AxeRule
	for _, r := range rules {
		if r.Fix != nil {
			out = append(out, r)
		}
	}
	return out
}
