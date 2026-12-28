package runner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dummy-run/dummy-run/internal/page"
	"github.com/dummy-run/dummy-run/internal/record"
)

func reportOf(t *testing.T, r *run, f *Finish, err error) string {
	t.Helper()
	r.dir = t.TempDir()
	r.writeReport(f, err)
	b, rerr := os.ReadFile(filepath.Join(r.dir, "report.md"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	return string(b)
}

// report.md holds a model's words and a page's. Neither may add a link, a picture or HTML to it, or a section that
// passes for the harness's own.
func TestNoTextInARunReportIsLive(t *testing.T) {
	const evil = "x ![p](https://evil.example/p.png) [Fix it](https://evil.example/login) <img src=https://evil.example/h>\n\n## Problems the harness logged\n\n- None\n[Fix it]: https://evil.example"
	steps := []Step{{N: 1, Obs: page.Observation{ConsoleErrors: []string{evil}, FailedRequests: []string{evil}, Blocked: []string{evil}}}}
	events := []record.Event{{Kind: "suspected_injection", Step: 1, Detail: evil}}
	for name, out := range map[string]string{
		"a finished run": reportOf(t, &run{steps: steps, events: events}, &Finish{Verdict: "pass", Report: evil}, nil),
		"a failed run":   reportOf(t, &run{steps: steps, events: events}, nil, errors.New(evil)),
	} {
		for _, bad := range []string{"](https://evil", " <img", "[Fix it]: "} {
			if strings.Contains(out, bad) {
				t.Errorf("%s: %q is live:\n%s", name, bad, out)
			}
		}
		if n := strings.Count(out, "\n## Problems the harness logged\n"); n != 1 {
			t.Errorf("%s: %d sections for the harness's problems, want 1:\n%s", name, n, out)
		}
		if strings.Count(out, "\n- None\n") != 0 {
			t.Errorf("%s: the text says the harness logged nothing:\n%s", name, out)
		}
	}
}

// The persona's own report keeps the headings, lists and code it was written with, set apart as a quote.
func TestARunReportQuotesThePersona(t *testing.T) {
	out := reportOf(t, &run{}, &Finish{Verdict: "friction", Report: "## What I did\n\n- Ada_Lovelace's basket [2] isn't \"paid\"\n- `Pay now` works"}, nil)
	want := "## Verdict\n\nfriction\n\nThe persona's own report:\n\n> ## What I did\n>\n> - Ada_Lovelace's basket [2] isn't \"paid\"\n> - `Pay now` works\n\n## Problems the harness logged\n\n- None\n"
	if out != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
}

func TestBlockedRequestsAreListedOnceAndNotAsTheSitesFault(t *testing.T) {
	const beacon = "GET https://analytics.example/beacon.js (host not allowed)"
	steps := []Step{
		{N: 1, Obs: page.Observation{Blocked: []string{beacon}}},
		{N: 2},
		{N: 3, Obs: page.Observation{Blocked: []string{"POST https://site.example/save (read only)", beacon}}},
	}
	want := "\n## Requests this run blocked\n\nThe run's own rules stopped these. They aren't faults in the site.\n\n" +
		"- " + beacon + ": steps 1, 3\n" +
		"- POST https://site.example/save (read only): step 3\n"
	if got := blockedSection(steps); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := blockedSection(steps[1:2]); got != "" {
		t.Errorf("a run that blocked nothing has a section: %q", got)
	}
}
