package a11y

import (
	"bytes"
	"strings"
	"testing"
	"unicode"
)

// A page's words reach the summary in a finding's details and in error messages. None of them may carry a terminal
// escape sequence or start a line that looks like the sweep's own.
func TestTheSummaryIsSafeToPrint(t *testing.T) {
	const evil = "x\x1b]0;t\x07\u009b2J\r\nFAIL https://forged.example/\n0 failing"
	r := &Report{Browser: "chrome", BrowserVersion: "1", AxeVersion: "4", PDFError: evil,
		PDFs: []PDFCheck{{URL: "https://site.example/a.pdf", Error: evil}},
		Results: []PageResult{{
			URL: "https://site.example/", Browser: "chrome", Skipped: evil, Error: evil, JourneysError: evil, LinksError: evil,
			HTMLError: evil, PDFError: evil, EngineErrors: map[string]string{"ibm": evil},
			ARIAChanges: &ARIAChanges{Added: []string{evil}, Removed: []string{evil}, AddedCount: 1, RemovedCount: 1},
			Violations: []Finding{{Rule: evil, Impact: evil, WCAG: []string{evil}, Help: evil, HelpURL: evil,
				Nodes: []Node{{Target: evil, Detail: evil, Screenshot: evil}}}},
		}}}
	var b bytes.Buffer
	r.WriteSummary(&b)
	for _, line := range strings.Split(b.String(), "\n") {
		if strings.ContainsFunc(line, unicode.IsControl) {
			t.Errorf("control characters survive: %q", line)
		}
		if strings.HasPrefix(line, "FAIL https://forged") || strings.HasPrefix(line, "0 failing") {
			t.Errorf("a page's text starts a line of its own: %q", line)
		}
	}
	if n := strings.Count(b.String(), "forged.example"); n < 15 {
		t.Errorf("only %d of the fields are in the summary, so the test checks less than it says", n)
	}
}
